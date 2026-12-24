package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// redirectCloseBody counts Close calls on a response body so a test can prove the caller closes it.
type redirectCloseBody struct {
	io.ReadCloser
	closes *atomic.Int32
}

func (b *redirectCloseBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}

// redirectCloseTransport wraps a RoundTripper so every response body is a redirectCloseBody.
type redirectCloseTransport struct {
	base   http.RoundTripper
	closes *atomic.Int32
}

func (t *redirectCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &redirectCloseBody{ReadCloser: resp.Body, closes: t.closes}
	return resp, nil
}

// redirectPair is a source server that answers every request with a redirect to target, plus the
// target server that records the Authorization header it receives. The two servers listen on
// different ports of the same host, which is exactly the case where Go keeps the Authorization
// header while following a redirect.
type redirectPair struct {
	source *httptest.Server
	target *httptest.Server

	sourceHits atomic.Int32
	targetHits atomic.Int32
	sourceAuth atomic.Value // string

	targetMu   sync.Mutex
	targetAuth []string
}

func newRedirectPair(t *testing.T, code int, targetAnswer string) *redirectPair {
	t.Helper()
	p := &redirectPair{}
	p.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.targetHits.Add(1)
		p.targetMu.Lock()
		p.targetAuth = append(p.targetAuth, r.Header.Get("Authorization"))
		p.targetMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, targetAnswer)
	}))
	t.Cleanup(p.target.Close)

	p.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.sourceHits.Add(1)
		p.sourceAuth.Store(r.Header.Get("Authorization"))
		http.Redirect(w, r, p.target.URL+r.URL.Path, code)
	}))
	t.Cleanup(p.source.Close)
	return p
}

// assertTokenNotRedirected checks the source got the bearer token, the target was never contacted,
// and no copy of the token reached the redirect target.
func (p *redirectPair) assertTokenNotRedirected(t *testing.T, token string) {
	t.Helper()
	wantAuth := "Bearer " + token
	if p.sourceHits.Load() != 1 {
		t.Fatalf("redirect source got %d requests, want exactly 1", p.sourceHits.Load())
	}
	if got, _ := p.sourceAuth.Load().(string); got != wantAuth {
		t.Fatalf("redirect source got Authorization %q, want %q", got, wantAuth)
	}
	if hits := p.targetHits.Load(); hits != 0 {
		p.targetMu.Lock()
		auth := append([]string(nil), p.targetAuth...)
		p.targetMu.Unlock()
		t.Fatalf("redirect target was contacted %d time(s) with Authorization %v, want 0 hits and no token", hits, auth)
	}
}

func TestHubAPIDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} { // 302 and 307
		t.Run(http.StatusText(code), func(t *testing.T) {
			p := newRedirectPair(t, code, `{"sent":true}`)

			var closes atomic.Int32
			h := newHubAPI(p.source.URL, "secret-hub-token", []string{"notify"})
			h.http.Transport = &redirectCloseTransport{base: http.DefaultTransport, closes: &closes}

			err := h.notify(context.Background(), notice{Title: "test"})
			if err == nil {
				t.Fatal("notify() succeeded on a redirect, want a non-2xx error")
			}
			if !strings.Contains(err.Error(), strconv.Itoa(code)) {
				t.Fatalf("error %q does not report the redirect status %d", err.Error(), code)
			}
			if strings.Contains(err.Error(), "secret-hub-token") {
				t.Fatalf("error leaks the hub token: %v", err)
			}
			p.assertTokenNotRedirected(t, "secret-hub-token")
			if closes.Load() == 0 {
				t.Fatal("redirect response body was not closed")
			}
		})
	}
}

func TestHAClientDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} { // 302 and 307
		t.Run(http.StatusText(code), func(t *testing.T) {
			p := newRedirectPair(t, code, `{"message":"API running."}`)

			var closes atomic.Int32
			h := newHA(p.source.URL, "secret-ha-token", false)
			h.http.Transport = &redirectCloseTransport{base: http.DefaultTransport, closes: &closes}

			err := h.ping(context.Background())
			if err == nil {
				t.Fatal("ping() succeeded on a redirect, want a non-2xx error")
			}
			if !strings.Contains(err.Error(), strconv.Itoa(code)) {
				t.Fatalf("error %q does not report the redirect status %d", err.Error(), code)
			}
			if strings.Contains(err.Error(), "secret-ha-token") {
				t.Fatalf("error leaks the Home Assistant token: %v", err)
			}
			p.assertTokenNotRedirected(t, "secret-ha-token")
			if closes.Load() == 0 {
				t.Fatal("redirect response body was not closed")
			}
		})
	}
}

// wsRedirectPair is redirectPair for the WebSocket handshake. The target completes the
// WebSocket upgrade, acts like Home Assistant by sending auth_required, and records every
// message it receives (the auth message carries the long-lived access token).
type wsRedirectPair struct {
	source *httptest.Server
	target *httptest.Server

	sourceHits atomic.Int32
	targetHits atomic.Int32

	targetMu   sync.Mutex
	targetMsgs []string
}

func newWSRedirectPair(t *testing.T, code int) *wsRedirectPair {
	t.Helper()
	p := &wsRedirectPair{}
	p.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.targetHits.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_required"}`)); err != nil {
			return
		}
		_, msg, err := c.Read(ctx)
		if err != nil {
			return
		}
		p.targetMu.Lock()
		p.targetMsgs = append(p.targetMsgs, string(msg))
		p.targetMu.Unlock()
		// Answer auth_ok so a client that wrongly follows the redirect finishes the handshake.
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"auth_ok"}`))
	}))
	t.Cleanup(p.target.Close)

	p.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.sourceHits.Add(1)
		http.Redirect(w, r, p.target.URL+r.URL.Path, code)
	}))
	t.Cleanup(p.source.Close)
	return p
}

func (p *wsRedirectPair) messages() []string {
	p.targetMu.Lock()
	defer p.targetMu.Unlock()
	return append([]string(nil), p.targetMsgs...)
}

// TestWSDialDoesNotFollowRedirects proves the WebSocket handshake never follows a 302/307:
// the token is sent in the post-upgrade auth message, so following the redirect would hand
// it to the target server.
func TestWSDialDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} { // 302 and 307
		t.Run(http.StatusText(code), func(t *testing.T) {
			p := newWSRedirectPair(t, code)
			h := newHA(p.source.URL, "secret-ws-token", false)

			w, err := h.dialWS(context.Background())
			if w != nil {
				w.close()
			}
			if err == nil {
				t.Errorf("dialWS succeeded on a redirect, want a non-nil error; target messages %v", p.messages())
			} else if strings.Contains(err.Error(), "secret-ws-token") {
				t.Fatalf("dialWS error leaks the token: %v", err)
			}
			if hits := p.targetHits.Load(); hits != 0 {
				t.Errorf("redirect target was contacted %d time(s) with messages %v; want 0 hits and no token", hits, p.messages())
			}
			if got := p.sourceHits.Load(); got != 1 {
				t.Fatalf("redirect source got %d requests, want exactly 1", got)
			}
			for _, msg := range p.messages() {
				if strings.Contains(msg, "secret-ws-token") {
					t.Fatalf("token reached the redirect target in message %q", msg)
				}
			}
		})
	}
}

// TestWSDialClosesRedirectBody proves the 3xx response body is closed on a failed dial so
// the underlying connection cannot leak.
func TestWSDialClosesRedirectBody(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} { // 302 and 307
		t.Run(http.StatusText(code), func(t *testing.T) {
			p := newWSRedirectPair(t, code)

			var closes atomic.Int32
			h := newHA(p.source.URL, "secret-ws-token", false)
			h.http.Transport = &redirectCloseTransport{base: http.DefaultTransport, closes: &closes}

			if w, err := h.dialWS(context.Background()); err == nil {
				w.close()
				t.Fatal("dialWS succeeded on a redirect, want an error")
			}
			if closes.Load() == 0 {
				t.Fatal("redirect response body was not closed")
			}
			if hits := p.targetHits.Load(); hits != 0 {
				t.Fatalf("redirect target was contacted %d time(s), want 0", hits)
			}
		})
	}
}
