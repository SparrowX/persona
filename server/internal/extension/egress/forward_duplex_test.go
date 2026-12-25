package egress

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A plain-HTTP request with a body sent through the egress proxy gets the upstream's whole answer even when the
// proxy's transport reads the body's end after the answer has started (testkit.HoldBodyEnd).
func TestForwardBodyOutlivesTheAnswer(t *testing.T) {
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

	p := newProxy(t, up.Listener.Addr().String(), nil)
	p.Register("ext", Rule{Hosts: []string{"api.example.com"}})

	srv := httptest.NewServer(testkit.HoldBodyEnd(p.handler("ext")))
	t.Cleanup(srv.Close)
	proxyURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	t.Cleanup(client.CloseIdleConnections)

	for i := range 3 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://api.example.com/stream", strings.NewReader(`{"text":"hello"}`))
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
