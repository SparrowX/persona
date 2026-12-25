package wa

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewHubAPIHTTPClientDefaults(t *testing.T) {
	h := newHubAPI("https://hub.example.invalid/", "scoped-hub-token")
	if h == nil {
		t.Fatal("newHubAPI returned nil")
	}
	if h.http == nil {
		t.Fatal("expected non-nil http.Client")
	}
	if h.http.Timeout != 2*time.Minute {
		t.Fatalf("http.Timeout = %v, want 2m0s", h.http.Timeout)
	}
	if h.http.Transport != nil {
		t.Fatalf("http.Transport = %T, want nil (default transport / sandbox proxy)", h.http.Transport)
	}
	if h.http.CheckRedirect == nil {
		t.Fatal("http.CheckRedirect is nil, want NoRedirectCheck")
	}
	if err := h.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}
}

func TestHubAPIDoesNotFollowRedirectsOrLeakBearerToken(t *testing.T) {
	const token = "scoped-hub-token-must-not-leak"

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var (
				targetHits atomic.Int32
				targetMu   sync.Mutex
				targetAuth []string
			)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				targetMu.Lock()
				targetAuth = append(targetAuth, r.Header.Get("Authorization"))
				targetMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"leaked"}`))
			}))
			defer target.Close()

			var (
				sourceHits atomic.Int32
				sourceMu   sync.Mutex
				sourceAuth string
			)
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sourceHits.Add(1)
				sourceMu.Lock()
				sourceAuth = r.Header.Get("Authorization")
				sourceMu.Unlock()
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			h := newHubAPI(source.URL, token)
			if h == nil {
				t.Fatal("newHubAPI returned nil")
			}

			var out map[string]any
			status, err := h.callWithStatus(context.Background(), http.MethodPost, "/api/v1/assistant/conversations", map[string]string{"prompt": "ping"}, &out)
			if err == nil {
				t.Fatalf("callWithStatus followed %d redirect and succeeded: out=%+v", code, out)
			}
			if status != code {
				t.Fatalf("status = %d, want %d", status, code)
			}
			he := hubErrorOf(err)
			if he == nil {
				t.Fatalf("error = %v (%T), want *hubError", err, err)
			}
			if he.status != code {
				t.Fatalf("hubError.status = %d, want %d", he.status, code)
			}
			if strings.Contains(err.Error(), token) {
				t.Fatalf("error leaked bearer token: %v", err)
			}
			if got := sourceHits.Load(); got != 1 {
				t.Fatalf("source received %d request(s), want 1", got)
			}
			sourceMu.Lock()
			gotSourceAuth := sourceAuth
			sourceMu.Unlock()
			if gotSourceAuth != "Bearer "+token {
				t.Fatalf("source Authorization = %q, want %q", gotSourceAuth, "Bearer "+token)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0", got)
			}
			targetMu.Lock()
			gotTargetAuth := append([]string(nil), targetAuth...)
			targetMu.Unlock()
			for _, auth := range gotTargetAuth {
				if auth != "" || strings.Contains(auth, token) {
					t.Fatalf("redirect target received Authorization header %q", auth)
				}
			}
		})
	}
}
