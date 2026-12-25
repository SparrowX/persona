package noderunner

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A tool-gate request with a body gets the node's whole answer even when the forwarder's transport reads the body's
// end after the answer has started (testkit.HoldBodyEnd).
func TestRunnerGateBodyOutlivesTheAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	dir := t.TempDir()
	if runtime.GOOS != "windows" {
		short, err := os.MkdirTemp("/tmp", "nrg-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(short) })
		dir = short
	}
	socket := filepath.Join(dir, "gate.sock")

	const size = 640 << 10
	want := make([]byte, size)
	for i := range want {
		want[i] = 'a' + byte(i%23)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	upstream := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	})}
	go upstream.Serve(ln)
	t.Cleanup(func() { _ = upstream.Close() })

	gate, _, err := newGateForwarder(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Close() })

	srv := httptest.NewServer(testkit.HoldBodyEnd(gate.Handler))
	t.Cleanup(srv.Close)

	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	for i := range 3 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/key/v1/stream", strings.NewReader(`{"text":"hello"}`))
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
