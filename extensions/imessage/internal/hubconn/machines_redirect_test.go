package hubconn

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// redirectTestToken is a fake Bearer token used only by the offline regression test; it is deliberately
// distinctive so an assertion can prove it never reaches the redirect target or an error string.
const redirectTestToken = "secret-hub-redirect-token-do-not-leak"

// redirectCloseBody counts Close calls on a response body so the test can prove the caller closes it.
type redirectCloseBody struct {
	io.ReadCloser
	closes *atomic.Int32
}

func (b *redirectCloseBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}

// redirectCloseTransport wraps every response body with a Close counter and counts round trips.
type redirectCloseTransport struct {
	base   http.RoundTripper
	opens  *atomic.Int32
	closes *atomic.Int32
}

func (t *redirectCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.opens.Add(1)
	resp.Body = &redirectCloseBody{ReadCloser: resp.Body, closes: t.closes}
	return resp, nil
}

// TestMachineNamerDoesNotFollowRedirects builds the real production namer client and points it at two offline
// servers on different ports: the source answers 302 or 307, the target must never be contacted. Both servers
// are loopback-only httptest listeners, so the test needs no network access beyond localhost.
func TestMachineNamerDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} { // 302 and 307
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			var targetMu sync.Mutex
			var targetAuth []string
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				targetMu.Lock()
				targetAuth = append(targetAuth, r.Header.Get("Authorization"))
				targetMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"machines":[{"id":"m-test","name":"Target Mac"}]}`)
			}))
			defer target.Close()

			var sourceHits atomic.Int32
			var sourceAuth atomic.Value // string
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sourceHits.Add(1)
				sourceAuth.Store(r.Header.Get("Authorization"))
				http.Redirect(w, r, target.URL+r.URL.Path, code)
			}))
			defer source.Close()

			n := NewMachineNamer(source.URL, redirectTestToken)
			client, ok := n.doer.(*http.Client)
			if !ok {
				t.Fatalf("production doer is %T, want *http.Client", n.doer)
			}
			var opens, closes atomic.Int32
			client.Transport = &redirectCloseTransport{base: client.Transport, opens: &opens, closes: &closes}

			name, err := n.fetchName(context.Background(), "m-test")
			if err == nil {
				t.Fatalf("fetchName succeeded with name %q after a %d redirect; want a non-2xx error", name, code)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(code)) {
				t.Fatalf("error %q does not report the redirect status %d", err.Error(), code)
			}
			if strings.Contains(err.Error(), redirectTestToken) {
				t.Fatalf("error text leaks the Hub token: %v", err)
			}

			if got, _ := sourceAuth.Load().(string); got != "Bearer "+redirectTestToken {
				t.Fatalf("source Authorization = %q, want %q", got, "Bearer "+redirectTestToken)
			}
			if hits := sourceHits.Load(); hits != 1 {
				t.Fatalf("source received %d requests, want exactly 1", hits)
			}
			if hits := targetHits.Load(); hits != 0 {
				targetMu.Lock()
				auths := append([]string(nil), targetAuth...)
				targetMu.Unlock()
				t.Fatalf("redirect target was contacted %d time(s) with Authorization %v; want 0 contacts", hits, auths)
			}
			targetMu.Lock()
			for _, auth := range targetAuth {
				if strings.Contains(auth, redirectTestToken) {
					t.Fatalf("redirect target received the Hub token in Authorization %q", auth)
				}
			}
			targetMu.Unlock()

			if got := opens.Load(); got != 1 {
				t.Fatalf("transport opened %d response(s), want exactly 1 (the redirect response only)", got)
			}
			if got := closes.Load(); got != opens.Load() || got == 0 {
				t.Fatalf("response body closed %d time(s) out of %d opened; want every opened body closed", got, opens.Load())
			}

			// The public Resolve path keeps its contract: any lookup failure, including the redirect refusal,
			// falls back to the configured machine id instead of exposing the redirect target's name.
			if got := n.Resolve(context.Background(), "m-test"); got != "m-test" {
				t.Fatalf("Resolve = %q, want the machine id fallback %q", got, "m-test")
			}
		})
	}
}
