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

func TestNewFetcherHTTPGuardAndDefaults(t *testing.T) {
	f := newFetcher()
	if f.Client == nil {
		t.Fatal("expected non-nil Client")
	}
	if f.Client.Timeout != 15*time.Second {
		t.Fatalf("Client.Timeout = %v, want 15s", f.Client.Timeout)
	}
	if f.Client.Transport != nil {
		t.Fatalf("Client.Transport = %T, want nil (default transport / sandbox proxy)", f.Client.Transport)
	}

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":20000,"data":{"items":[]}}`))
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			f := newFetcher()
			_, err := f.doGet(context.Background(), source.URL+"/apiv1/finance/macrodatas")
			if err == nil {
				t.Fatalf("doGet followed %d redirect; want error", code)
			}
			if !strings.Contains(err.Error(), "HTTP 30") {
				t.Fatalf("doGet error = %v, want HTTP 30x error", err)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0", got)
			}
		})
	}
}
