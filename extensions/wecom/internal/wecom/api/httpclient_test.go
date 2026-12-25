package api

import (
	"errors"
	"net/http"
	"testing"
)

func TestNewDefaultHTTPClientHasNoTimeoutAndGuard(t *testing.T) {
	c, err := New(Options{
		BotID:  "bot",
		Secret: "secret",
		URL:    "wss://example.test/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.opt.HTTP == nil {
		t.Fatal("default HTTP client is nil")
	}
	if c.opt.HTTP.Timeout != 0 {
		t.Fatalf("default HTTP client Timeout = %v, want 0 (WebSocket dial refuses a timeout)", c.opt.HTTP.Timeout)
	}
	if err := c.opt.HTTP.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

func TestNewKeepsInjectedHTTPClientUntouched(t *testing.T) {
	shared := &http.Client{Timeout: 0}
	c, err := New(Options{
		BotID:  "bot",
		Secret: "secret",
		URL:    "wss://example.test/",
		HTTP:   shared,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.opt.HTTP != shared {
		t.Fatal("New must keep the caller's client as supplied; open() clones it per dial")
	}
	if shared.CheckRedirect != nil {
		t.Fatal("injected client CheckRedirect was modified by New")
	}
}
