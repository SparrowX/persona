package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/testkit"
)

// A request with a body relayed to an extension program on another computer gets the whole answer even when the
// proxy's transport reads the body's end after the answer has started (testkit.HoldBodyEnd).
func TestNodeProgramBodyOutlivesTheAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	const size = 640 << 10
	want := relayBody(size)
	dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(dev.Close)

	h, _ := extensionTestHub(t)
	h.routes() // register the manager's routes on h.apiMux
	extensionHTTPNode(t, h, "box", dev.Listener.Addr().String())

	pkg := helperPackage(t)
	raw, err := os.ReadFile(filepath.Join(pkg, extension.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, extension.ManifestFile),
		[]byte(strings.Replace(string(raw), `"machines": "computers"`, `"machines": "computers", "http": true`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := h.extensions.reg
	pv, err := reg.Preview(ctx, "dir:"+pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConfig(ctx, "example-helper", json.RawMessage(`{"computers": ["box"]}`), "test"); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(nil)
	srv.Config = h.relayServer()
	srv.Config.Handler = testkit.HoldBodyEnd(srv.Config.Handler)
	srv.Start()
	t.Cleanup(srv.Close)

	url := srv.URL + "/api/v1/extensions/example-helper/-/machines/box/stream"
	for i := range 3 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"text":"Good morning"}`))
		req.Header = relayedFromPhone(ctx, url).Header
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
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
