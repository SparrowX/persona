package main

import (
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// redirectCloseTransport wraps the transport so a test can prove the caller
// closes the body of the 3xx response returned by CheckRedirect
// (ErrUseLastResponse leaves the redirect body to the caller).
type redirectCloseTransport struct {
	base   http.RoundTripper
	closed *atomic.Bool
}

func (t *redirectCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &redirectCloseBody{ReadCloser: resp.Body, closed: t.closed}
	return resp, nil
}

type redirectCloseBody struct {
	io.ReadCloser
	closed *atomic.Bool
}

func (b *redirectCloseBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

// redirectPair is a source server that bounces every request with status to a
// second server on another port. The target records any credential headers it
// happens to receive.
type redirectPair struct {
	source *httptest.Server
	target *httptest.Server

	targetHits atomic.Int32

	mu            sync.Mutex
	targetAPIKeys []string
	targetAuth    []string
	sourceAPIKey  string
	sourceAuth    string
}

func newRedirectPair(t *testing.T, status int) *redirectPair {
	t.Helper()
	p := &redirectPair{}
	p.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.targetHits.Add(1)
		p.mu.Lock()
		p.targetAPIKeys = append(p.targetAPIKeys, r.Header.Get("X-MBX-APIKEY"))
		p.targetAuth = append(p.targetAuth, r.Header.Get("Authorization"))
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(p.target.Close)

	p.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.sourceAPIKey = r.Header.Get("X-MBX-APIKEY")
		p.sourceAuth = r.Header.Get("Authorization")
		p.mu.Unlock()
		w.Header().Set("Location", p.target.URL+"/leaked")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "redirect")
	}))
	t.Cleanup(p.source.Close)

	src, err := url.Parse(p.source.URL)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := url.Parse(p.target.URL)
	if err != nil {
		t.Fatal(err)
	}
	if src.Port() == dst.Port() {
		t.Fatalf("redirect servers must listen on different ports, both on %s", src.Port())
	}
	return p
}

// sourceHeaders returns the credential headers the source server recorded.
// The handler writes them under mu, so every read goes through the same lock.
func (p *redirectPair) sourceHeaders() (apiKey, auth string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sourceAPIKey, p.sourceAuth
}

// assertTargetUntouched fails unless the redirect target was never visited and
// never saw a credential header.
func (p *redirectPair) assertTargetUntouched(t *testing.T) {
	t.Helper()
	if hits := p.targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target was requested %d time(s); redirects must not be followed", hits)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.targetAPIKeys {
		if k != "" {
			t.Fatalf("redirect target received X-MBX-APIKEY %q", k)
		}
	}
	for _, a := range p.targetAuth {
		if a != "" {
			t.Fatalf("redirect target received Authorization %q", a)
		}
	}
}

// TestAuthenticatedClientsDoNotFollowRedirects covers both credential paths in
// the extension (the Binance X-MBX-APIKEY header and the Hub Bearer token) for
// 302 and 307 bounces to a second authority. The target must never be reached,
// the call must fail without echoing the secret, and the 3xx body must close.
func TestAuthenticatedClientsDoNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Run("X-MBX-APIKEY", func(t *testing.T) {
				pair := newRedirectPair(t, status)
				const apiKey = "test-redirect-apikey-7f3a9c2e1b5d"

				hc := newHTTPClient(nil, func() (*url.URL, error) { return nil, nil }, 5*time.Second)
				var bodyClosed atomic.Bool
				hc.Transport = &redirectCloseTransport{base: &http.Transport{}, closed: &bodyClosed}

				c := newClient(hc, &signer{apiKey: apiKey, priv: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))})
				c.offsetAt = time.Now() // keep syncTime off the network
				c.hostURL = func(string) string { return pair.source.URL }

				err := c.signed(context.Background(), hostSpot, http.MethodGet, "/api/v3/account", nil, nil)
				if err == nil {
					t.Fatal("a 3xx answer must make the signed Binance call fail")
				}
				if strings.Contains(err.Error(), apiKey) {
					t.Fatalf("error leaks the API key: %v", err)
				}
				sourceAPIKey, _ := pair.sourceHeaders()
				if sourceAPIKey != apiKey {
					t.Fatalf("source received X-MBX-APIKEY %q, want %q (test must carry the credential)", sourceAPIKey, apiKey)
				}
				pair.assertTargetUntouched(t)
				if !bodyClosed.Load() {
					t.Fatal("the 3xx response body was not closed")
				}
			})

			t.Run("Hub-Bearer", func(t *testing.T) {
				pair := newRedirectPair(t, status)
				const token = "test-redirect-hub-token-2d4c8a1f90e6"

				h := newHubNotifier(pair.source.URL, token)
				var bodyClosed atomic.Bool
				h.http.Transport = &redirectCloseTransport{base: &http.Transport{}, closed: &bodyClosed}

				err := h.send(context.Background(), event{Title: "redirect probe", Body: "body"})
				if err == nil {
					t.Fatal("a 3xx answer must make the Hub notify call fail")
				}
				if strings.Contains(err.Error(), token) {
					t.Fatalf("error leaks the Hub token: %v", err)
				}
				_, sourceAuth := pair.sourceHeaders()
				if want := "Bearer " + token; sourceAuth != want {
					t.Fatalf("source received Authorization %q, want %q (test must carry the credential)", sourceAuth, want)
				}
				pair.assertTargetUntouched(t)
				if !bodyClosed.Load() {
					t.Fatal("the 3xx response body was not closed")
				}
			})
		})
	}
}

// TestAllAuthenticatedClientsInstallNoRedirectPolicy pins the policy on every
// client construction site, including the plain client used when hostURL is
// set (settings key check and tests).
func TestAllAuthenticatedClientsInstallNoRedirectPolicy(t *testing.T) {
	check := func(t *testing.T, hc *http.Client) {
		t.Helper()
		if hc.CheckRedirect == nil {
			t.Fatal("CheckRedirect is not set")
		}
		if err := hc.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
			t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
		}
	}

	t.Run("newHTTPClient", func(t *testing.T) {
		check(t, newHTTPClient(nil, func() (*url.URL, error) { return nil, nil }, time.Second))
	})
	t.Run("newHubNotifier", func(t *testing.T) {
		check(t, newHubNotifier("http://127.0.0.1:1", "token").http)
	})
	t.Run("app.httpClient hostURL branch", func(t *testing.T) {
		a := &app{hostURL: func(string) string { return "http://127.0.0.1:1" }}
		check(t, a.httpClient(nil, time.Second))
	})
}
