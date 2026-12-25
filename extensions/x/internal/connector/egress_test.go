package connector

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPClientPreservesTimeoutAndTransport(t *testing.T) {
	client, err := Egress{}.HTTPClient(20 * time.Second)
	if err != nil {
		t.Fatalf("HTTPClient: %v", err)
	}
	if client.Timeout != 20*time.Second {
		t.Fatalf("Timeout = %v, want 20s", client.Timeout)
	}
	if _, ok := client.Transport.(*http.Transport); !ok {
		t.Fatalf("Transport = %T, want *http.Transport", client.Transport)
	}
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

func TestHTTPClientWiresExplicitProxy(t *testing.T) {
	for _, proxy := range []string{
		"http://user:pass@127.0.0.1:3128",
		"socks5://127.0.0.1:1080",
	} {
		client, err := Egress{Proxy: proxy}.HTTPClient(5 * time.Second)
		if err != nil {
			t.Fatalf("%s: HTTPClient: %v", proxy, err)
		}
		tr, ok := client.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("%s: Transport = %T, want *http.Transport", proxy, client.Transport)
		}
		req, err := http.NewRequest(http.MethodGet, "https://api.x.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := tr.Proxy(req)
		if err != nil {
			t.Fatalf("%s: Proxy: %v", proxy, err)
		}
		if u == nil || u.Host != "127.0.0.1:3128" && u.Host != "127.0.0.1:1080" {
			t.Fatalf("%s: proxy = %v", proxy, u)
		}
	}
}

func TestHTTPClientRejectsMalformedProxy(t *testing.T) {
	client, err := Egress{Proxy: "ftp://proxy.example:8080"}.HTTPClient(time.Second)
	if err == nil {
		t.Fatal("expected malformed proxy error")
	}
	if client != nil {
		t.Fatalf("client = %v, want nil on parse error", client)
	}
}

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	client, err := Egress{}.HTTPClient(time.Second)
	if err != nil {
		t.Fatalf("HTTPClient: %v", err)
	}
	calls := 0
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"http://redirect.target/"}},
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    req,
		}, nil
	})
	resp, err := client.Get("http://example.test/start")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 returned to caller", resp.StatusCode)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1 (redirect not followed)", calls)
	}
}
