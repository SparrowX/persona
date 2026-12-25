package hubapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestDefaultClientDoesNotFollowRedirects covers the nil-Client fallback that carries the
// hub bearer token: a 3xx must be returned to the caller instead of replayed to a target.
func TestDefaultClientDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-placeholder" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, target.URL+"/landed", http.StatusFound)
	}))
	defer source.Close()

	h := &HTTP{Base: source.URL, Token: "tok-placeholder"}
	var out map[string]any
	err := h.get(context.Background(), "test", "/start", nil, &out)
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusFound {
		t.Fatalf("get error = %v, want 302 apiError", err)
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", got)
	}
}

// TestInjectedClientIsNotMutated ensures a caller-supplied client keeps its own policy and
// settings even though the fallback path is guarded.
func TestInjectedClientIsNotMutated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	original := &http.Client{Timeout: 7 * time.Second}
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: original}
	if err := h.get(context.Background(), "test", "/ok", nil, nil); err != nil {
		t.Fatalf("get: %v", err)
	}
	if original.CheckRedirect != nil {
		t.Fatal("injected client's CheckRedirect was modified")
	}
	if original.Timeout != 7*time.Second {
		t.Fatalf("injected client timeout changed: %v", original.Timeout)
	}
}
