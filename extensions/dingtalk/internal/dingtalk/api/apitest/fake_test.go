package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadJSONAcceptsSmallBody(t *testing.T) {
	var payload map[string]int
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(`{"ok":1}`))
	if !readJSON(req, &payload) || payload["ok"] != 1 {
		t.Fatalf("small JSON body not decoded: %+v", payload)
	}
}

func TestReadJSONRejectsMalformedBody(t *testing.T) {
	var payload map[string]int
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader("{not-json"))
	if readJSON(req, &payload) {
		t.Fatal("malformed JSON must be rejected")
	}
}

func TestReadJSONRejectsOversizedBody(t *testing.T) {
	var payload map[string]int
	// One byte past the bound: ReadBounded must stop early and report too large.
	body := strings.Repeat("a", maxWebhookBody+1)
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	if readJSON(req, &payload) {
		t.Fatal("oversized request body must be rejected without buffering it fully")
	}
}
