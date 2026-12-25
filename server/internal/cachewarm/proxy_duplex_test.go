package cachewarm

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A model request with a body sent through the cache-warm proxy to an HTTP/1 upstream gets the whole answer even when
// the proxy's transport reads the body's end after the answer has started (testkit.HoldBodyEnd).
func TestProxyBodyOutlivesTheAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	const size = 640 << 10
	want := make([]byte, size)
	for i := range want {
		want[i] = 'a' + byte(i%23)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		for rem := want; len(rem) > 0; {
			piece := rem[:min(len(rem), 16<<10)]
			rem = rem[len(piece):]
			if _, err := w.Write(piece); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(up.Close)

	p, err := New("session-example", up.URL+"/provider", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)

	srv := httptest.NewServer(testkit.HoldBodyEnd(p.server.Handler))
	t.Cleanup(srv.Close)

	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	for i := range 3 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+p.prefix+"/v1/messages", strings.NewReader(`{"text":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, want) {
			t.Fatalf("request %d: %d, %d of %d bytes, %v", i, res.StatusCode, len(b), size, err)
		}
	}
}
