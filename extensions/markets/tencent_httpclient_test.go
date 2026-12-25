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

func TestNewTencentHTTPGuardAndDefaults(t *testing.T) {
	tx := newTencent(tencentBase)
	if tx.http == nil {
		t.Fatal("expected non-nil http.Client")
	}
	if tx.http.Timeout != 15*time.Second {
		t.Fatalf("http.Timeout = %v, want 15s", tx.http.Timeout)
	}
	if tx.http.Transport != nil {
		t.Fatalf("http.Transport = %T, want nil (default transport / sandbox proxy)", tx.http.Transport)
	}

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`v_sh600519="1~test";`))
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			tx := newTencent(tencentHosts{quote: source.URL, search: source.URL, kline: source.URL, mkline: source.URL})
			_, err := tx.fetch(context.Background(), source.URL+"/q=sh600519")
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
