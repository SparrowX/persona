package wa

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPClientPreservesTransportAndTimeout(t *testing.T) {
	hc := ProxyConfig{}.HTTPClient(20 * time.Second)
	if hc.Timeout != 20*time.Second {
		t.Fatalf("Timeout = %v, want 20s", hc.Timeout)
	}
	tr, ok := hc.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *http.Transport", hc.Transport)
	}
	if tr.DialContext == nil {
		t.Fatal("custom DialContext was dropped")
	}
	if tr.TLSHandshakeTimeout != 15*time.Second {
		t.Fatalf("TLSHandshakeTimeout = %v, want 15s", tr.TLSHandshakeTimeout)
	}
	if tr.ResponseHeaderTimeout != 20*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 20s", tr.ResponseHeaderTimeout)
	}
	if err := hc.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/avatar", http.StatusFound)
	}))
	defer source.Close()

	hc := ProxyConfig{}.HTTPClient(20 * time.Second)
	resp, err := hc.Get(source.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 returned to caller", resp.StatusCode)
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", got)
	}
}

func TestHTTPClientWiresProxyFunction(t *testing.T) {
	proxy, err := url.Parse("http://127.0.0.1:3128")
	if err != nil {
		t.Fatal(err)
	}
	cfg := ProxyConfig{
		URL:     proxy,
		EnvFunc: func(*url.URL) (*url.URL, error) { return proxy, nil },
	}
	hc := cfg.HTTPClient(time.Second)
	tr := hc.Transport.(*http.Transport)
	req, err := http.NewRequest(http.MethodGet, "https://web.whatsapp.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tr.Proxy(req)
	if err != nil {
		t.Fatalf("Proxy: %v", err)
	}
	if got == nil || got.Host != "127.0.0.1:3128" {
		t.Fatalf("proxy = %v, want 127.0.0.1:3128", got)
	}
}
