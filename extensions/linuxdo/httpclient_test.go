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

func TestNewSiteHTTPGuardAndDefaults(t *testing.T) {
	s := newSite("https://example.invalid")
	if s.http == nil {
		t.Fatal("expected non-nil http.Client")
	}
	if s.http.Timeout != 20*time.Second {
		t.Fatalf("http.Timeout = %v, want 20s", s.http.Timeout)
	}
	if s.http.Transport != nil {
		t.Fatalf("http.Transport = %T, want nil (default transport / sandbox proxy)", s.http.Transport)
	}

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<rss><channel></channel></rss>`))
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			s := newSite(source.URL)
			_, err := s.fetch(context.Background(), "/latest.rss")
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
