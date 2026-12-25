package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewClientHTTPGuardAndDefaults(t *testing.T) {
	c := newClient("secret-amap-key", "", func(string, ...any) {})
	if c.http == nil {
		t.Fatal("expected non-nil http.Client")
	}
	if c.http.Timeout != 8*time.Second {
		t.Fatalf("http.Timeout = %v, want 8s", c.http.Timeout)
	}
	if c.http.Transport != nil {
		t.Fatalf("http.Transport = %T, want nil (default transport / sandbox proxy)", c.http.Transport)
	}

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"status":"1"}`))
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			c := newClient("secret-amap-key", "", func(string, ...any) {})
			c.base = source.URL
			_, err := c.ask(context.Background(), "/v3/geocode/geo", url.Values{"address": {"test"}}, "secret-amap-key")
			if err == nil {
				t.Fatalf("ask followed %d redirect; want error", code)
			}
			if !strings.Contains(err.Error(), http.StatusText(code)) && !strings.Contains(err.Error(), "HTTP 30") {
				t.Fatalf("ask error = %v, want HTTP 30x error", err)
			}
			if strings.Contains(err.Error(), "secret-amap-key") {
				t.Fatalf("ask error leaked API key: %v", err)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0", got)
			}
		})
	}
}
