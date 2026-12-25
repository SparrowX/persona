package ilink

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

type httpRoundTrip struct{}

func (httpRoundTrip) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected request")
}

type redirectRoundTrip struct {
	calls int
}

func (r *redirectRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls++
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": []string{"https://redirect.target/"}},
		Body:       io.NopCloser(bytes.NewReader(nil)),
		Request:    req,
	}, nil
}

func TestDefaultClientHasNoTimeoutAndRedirectGuard(t *testing.T) {
	c, err := New(Options{BaseURL: AuthOrigin, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if c.http.Timeout != 0 {
		t.Fatalf("default client Timeout = %v, want 0 so long polls keep their context budget", c.http.Timeout)
	}
	if err := c.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

func TestInjectedClientIsCopiedWithoutMutation(t *testing.T) {
	rt := &httpRoundTrip{}
	shared := &http.Client{Timeout: 7 * time.Second, Transport: rt}
	c, err := New(Options{BaseURL: AuthOrigin, HTTP: shared})
	if err != nil {
		t.Fatal(err)
	}
	if c.http == shared {
		t.Fatal("New must copy the injected client")
	}
	if shared.CheckRedirect != nil {
		t.Fatal("injected client CheckRedirect was modified")
	}
	if c.http.Timeout != 7*time.Second {
		t.Fatalf("Timeout = %v, want copied 7s", c.http.Timeout)
	}
	if c.http.Transport != rt {
		t.Fatal("Transport was not preserved")
	}
	if err := c.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("copy CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	c, err := New(Options{BaseURL: AuthOrigin, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	calls := &redirectRoundTrip{}
	c.http.Transport = calls
	resp, err := c.http.Get("https://ilinkai.weixin.qq.com/start")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 returned to caller", resp.StatusCode)
	}
	if calls.calls != 1 {
		t.Fatalf("transport calls = %d, want 1 (redirect not followed)", calls.calls)
	}
}
