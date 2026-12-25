package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestPostFallbackClientRefusesRedirects covers the zero-value hubAPI path (http nil) that
// previously fell back to http.DefaultClient: the bearer token must never be replayed to a
// redirect target.
func TestPostFallbackClientRefusesRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-hub-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, target.URL+"/landed", http.StatusFound)
	}))
	defer source.Close()

	h := &hubAPI{url: source.URL, token: "secret-hub-token", scopes: []string{"notify"}}
	if err := h.notify(context.Background(), notice{Title: "t"}); err == nil {
		t.Fatal("notify followed the redirect; want the 3xx reported as an error")
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", got)
	}
}
