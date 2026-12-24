package remind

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

// TestHubDoesNotFollowRedirects proves the credentialed Hub client stops at 302/307 instead of
// carrying the bearer token to a different port or host. The 3xx reply is reported as an error,
// the error text never contains the token, and the response body is closed.
func TestHubDoesNotFollowRedirects(t *testing.T) {
	const token = "secret-household-hub-token"
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} { // 302 and 307
		t.Run(http.StatusText(code), func(t *testing.T) {
			p := newRedirectPair(t, code, `{"sent":true}`)

			var closes atomic.Int32
			h := NewHub(p.source.URL, token, []string{ScopeNotify})
			h.http.Transport = &redirectCloseTransport{base: http.DefaultTransport, closes: &closes}

			err := h.Notify(context.Background(), Notice{Title: "redirect probe"})
			if err == nil {
				t.Fatal("Notify succeeded on a redirect, want a non-2xx error")
			}
			if !strings.Contains(err.Error(), strconv.Itoa(code)) {
				t.Fatalf("error %q does not report the redirect status %d", err.Error(), code)
			}
			if strings.Contains(err.Error(), token) {
				t.Fatalf("error leaks the hub token: %v", err)
			}
			p.assertTokenNotRedirected(t, token)
			if closes.Load() == 0 {
				t.Fatal("redirect response body was not closed")
			}
		})
	}
}
