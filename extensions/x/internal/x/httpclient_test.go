package x

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type xRoundTrip struct{}

func (xRoundTrip) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected request")
}

func TestHTTPClientDefaultTimeoutAndGuard(t *testing.T) {
	c := httpClient(Settings{}, nil)
	if c.Timeout != 30*time.Second {
		t.Fatalf("Timeout = %v, want 30s", c.Timeout)
	}
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

func TestHTTPClientBadProxyFailsClosed(t *testing.T) {
	c := httpClient(Settings{Proxy: "ftp://proxy.example:21"}, nil)
	req, err := http.NewRequest(http.MethodGet, "https://api.x.com/2/users/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Transport.RoundTrip(req)
	if err == nil || !strings.Contains(err.Error(), "proxy setting") {
		t.Fatalf("RoundTrip error = %v, want proxy-setting failure", err)
	}
}

func TestHTTPClientInjectedIsCopiedWithoutMutation(t *testing.T) {
	rt := &xRoundTrip{}
	in := &http.Client{Timeout: 5 * time.Second, Transport: rt}
	out := httpClient(Settings{}, in)
	if out == in {
		t.Fatal("injected client must be copied")
	}
	if in.CheckRedirect != nil {
		t.Fatal("injected client CheckRedirect was modified")
	}
	if out.Timeout != 5*time.Second || out.Transport != rt {
		t.Fatalf("copy lost settings: timeout=%v transport=%T", out.Timeout, out.Transport)
	}
	if err := out.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("copy CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}
