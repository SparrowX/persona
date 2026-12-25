package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// A preview request with a body over HTTP/1.1 gets the dev server's whole answer even when the proxy's transport
// reads the body's end after the answer has started (testkit.HoldBodyEnd).
func TestPreviewBodyOutlivesTheAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	want := heldAnswer()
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
	devPort := dev.Listener.Addr().(*net.TCPAddr).Port

	dir := t.TempDir()
	store := newPreviewTokenStore()
	devTok := addTestDeviceToken(t, store, "dev_web1", "web", roleFull)

	certDir := t.TempDir()
	wildCert, wildKey, _ := generateTestCertFiles(t, certDir, "wild", []string{"*.preview.example.test"})
	hubCert, hubKey, _ := generateTestCertFiles(t, certDir, "hub", []string{"hub.example.test"})

	h := newPreviewOriginTestHub(t, dir, store)
	h.cfg.Listen = "127.0.0.1:0"
	h.cfg.Public = PublicConfig{TLSListen: "127.0.0.1:0", CertFile: hubCert, KeyFile: hubKey}
	h.cfg.Preview = PreviewConfig{
		Domain:   "preview.example.test",
		CertFile: wildCert,
		KeyFile:  wildKey,
	}
	portNode(t, h, []proto.Session{{SessionID: "s1", Ports: []proto.Port{{Port: devPort, Title: "Dev"}}}})
	runPublicTestHub(t, h)

	tlsPort, _ := h.tlsPin()
	tlsAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(tlsPort))
	hubOrigin := "https://hub.example.test:" + strconv.Itoa(tlsPort)

	insecureTLS := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	noRedir := hostMappedClient(tlsAddr, insecureTLS, nil, false)
	defer noRedir.CloseIdleConnections()

	res, grant := requestPreviewGrant(t, noRedir, hubOrigin, devTok, "m1", devPort, "/stream", hubOrigin)
	if res.StatusCode != http.StatusOK || grant.URL == "" || grant.Origin == "" {
		t.Fatalf("grant failed: status=%d grant=%+v", res.StatusCode, grant)
	}
	redeemRes, err := noRedir.Get(grant.URL)
	if err != nil {
		t.Fatal(err)
	}
	redeemRes.Body.Close()
	if redeemRes.StatusCode != http.StatusFound {
		t.Fatalf("redeem status=%d, want 302", redeemRes.StatusCode)
	}
	var previewCookie *http.Cookie
	for _, c := range redeemRes.Cookies() {
		if c.Name == previewCookieName {
			previewCookie = c
		}
	}
	if previewCookie == nil {
		t.Fatalf("missing %s cookie", previewCookieName)
	}

	held := httptest.NewUnstartedServer(testkit.HoldBodyEnd(hubedge.IdleBodies(h.routes())))
	held.StartTLS() // EnableHTTP2 is off: HTTP/1.1
	t.Cleanup(held.Close)

	heldClient := hostMappedClient(held.Listener.Addr().String(), insecureTLS, nil, false)
	defer heldClient.CloseIdleConnections()

	for i := range 3 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, grant.Origin+"/stream", strings.NewReader(`{"text":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(previewCookie)
		resp, err := heldClient.Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, want) {
			t.Fatalf("request %d: %d, %d of %d bytes, %v", i, resp.StatusCode, len(b), len(want), err)
		}
	}
}
