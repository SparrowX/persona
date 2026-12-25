package hub

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestClientParsing(t *testing.T) {
	if got := requestClientOf(context.Background()); got != (requestClient{}) {
		t.Fatal(got)
	}
	if got := parseRequestClient("android/1.2.3"); got.Platform != "android" || got.Version != "1.2.3" {
		t.Fatalf("adapter: %+v", got)
	}
	if got := parseRequestClient("android"); got != (requestClient{}) {
		t.Fatalf("accepted malformed token: %+v", got)
	}
	// The 12-digit Apple build survives int64 parsing from both header and WS query.
	const apple int64 = 202612241200
	h := httptest.NewRequest("GET", "/api/v1/read-settings", nil)
	h.Header.Set("X-Persona-App-Build", "202612241200")
	h.Header.Set("X-Persona-Channel", "beta")
	if c := declaredClient(h); c.Build != apple || c.Channel != "beta" {
		t.Fatalf("header identity: %+v", c)
	}
	q := httptest.NewRequest("GET", "/api/v1/ws?app_build=202612241200&channel=beta", nil)
	if c := declaredClient(q); c.Build != apple || c.Channel != "beta" {
		t.Fatalf("query identity: %+v", c)
	}
}

func TestRequestClientContextAndLogs(t *testing.T) {
	for _, path := range []string{"/api/v1/machines", "/api/v1/ws"} {
		t.Run(path, func(t *testing.T) {
			h := newTestHub(t)
			var logs bytes.Buffer
			h.logger = log.New(&logs, "", 0)
			handler := logRequests(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := requestClientOf(r.Context()); got.Platform != "android" || got.Version != "1.2" || got.Instance != "tab-1" {
					t.Fatalf("context: %+v", got)
				}
				writeErr(w, 401, errors.New("invalid token"))
			}))
			r := httptest.NewRequest("GET", path+"?token=example-secret", nil)
			r.Header.Set("X-Persona-Client", "android/1.2")
			r.Header.Set("X-Persona-Client-Instance", "tab-1")
			r.Header.Set("X-Client-Request-Id", "1234abcd")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if got := logs.String(); !strings.Contains(got, `client="android/1.2"`) || strings.Contains(got, "example-secret") || !strings.Contains(got, "[1234abcd]") {
				t.Fatalf("log: %q", got)
			}
			if w.Header().Get("X-Request-Id") != "1234abcd" {
				t.Fatal(w.Header())
			}
		})
	}
}

func TestRequestClientLegacyLogs(t *testing.T) {
	h := newTestHub(t)
	var logs bytes.Buffer
	h.logger = log.New(&logs, "", 0)
	handler := logRequests(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := requestClientOf(r.Context()); got != (requestClient{}) {
			t.Fatal(got)
		}
		writeErr(w, 404, errors.New("not found"))
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/missing", nil))
	if strings.Contains(logs.String(), "client=") {
		t.Fatalf("legacy log changed: %s", logs.String())
	}
}
