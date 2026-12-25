package volcvideo

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
)

func TestNewPluginHTTPGuardAndDefaults(t *testing.T) {
	pl := New(log.New(io.Discard, "", 0))
	if pl.http == nil {
		t.Fatal("expected non-nil http.Client")
	}
	if pl.http.Timeout != 20*time.Second {
		t.Fatalf("http.Timeout = %v, want 20s", pl.http.Timeout)
	}
	if pl.http.Transport != nil {
		t.Fatalf("http.Transport = %T, want nil (default transport / sandbox proxy)", pl.http.Transport)
	}
	if pl.http.CheckRedirect == nil {
		t.Fatal("expected non-nil CheckRedirect on Plugin.http")
	}

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer target.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), code)
			}))
			defer source.Close()

			pl := New(log.New(io.Discard, "", 0))
			pl.base = source.URL
			pl.key = "ark-secret-key"

			c, err := pl.client()
			if err != nil {
				t.Fatalf("pl.client(): %v", err)
			}
			err = c.CheckKey(context.Background())
			arkErr, ok := ark.AsError(err)
			if !ok || arkErr.Status != code {
				t.Fatalf("CheckKey error = %v, want *ark.Error with status %d", err, code)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0", got)
			}
		})
	}
}
