package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewClientHTTPGuardAndDefaults(t *testing.T) {
	c := newClient()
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
				_, _ = w.Write([]byte(`{"current":{}}`))
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			c := newClient()
			_, err := c.fetch(context.Background(), source.URL+"/v1/forecast")
			if err == nil {
				t.Fatalf("fetch followed %d redirect; want error", code)
			}
			if !strings.Contains(err.Error(), "HTTP 30") {
				t.Fatalf("fetch error = %v, want HTTP 30x error", err)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0", got)
			}
		})
	}
}
