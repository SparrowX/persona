package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMyMemoryHTTPClientGuardAndImmutability(t *testing.T) {
	t.Run("nil client uses safe 6s default", func(t *testing.T) {
		c := (myMemory{}).httpClient()
		if c.Timeout != 6*time.Second {
			t.Fatalf("Timeout = %v, want 6s", c.Timeout)
		}
		if c.Transport != nil {
			t.Fatalf("Transport = %T, want nil (default transport / sandbox proxy)", c.Transport)
		}

		for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/landed", code)
			}))
			defer source.Close()

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, source.URL+"/get", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Do(req)
			if err != nil {
				t.Fatalf("Do(%d): %v", code, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != code {
				t.Fatalf("StatusCode = %d, want %d", resp.StatusCode, code)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0", got)
			}
		}
	})

	t.Run("injected client cloned without mutation and blocks redirects", func(t *testing.T) {
		var calls atomic.Int32
		rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			hdr := make(http.Header)
			hdr.Set("Location", "https://redirect.example.invalid/steal")
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})
		caller := &http.Client{Timeout: 3 * time.Second, Transport: rt}
		tr := myMemory{client: caller}

		cloned := tr.httpClient()
		if cloned.Timeout != 3*time.Second {
			t.Fatalf("cloned Timeout = %v, want 3s", cloned.Timeout)
		}
		if cloned.Transport == nil {
			t.Fatal("cloned Transport is nil, want caller transport")
		}
		if caller.CheckRedirect != nil {
			t.Fatal("caller client CheckRedirect was mutated")
		}

		_, err := tr.Translate(context.Background(), "hello", "zh-CN")
		if err == nil || !strings.Contains(err.Error(), "translator HTTP 302") {
			t.Fatalf("Translate error = %v, want translator HTTP 302", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("transport received %d call(s), want 1 (redirect not followed)", got)
		}
	})
}
