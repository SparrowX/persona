package extmgr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const speechSetupPath = "/api/v1/extensions/-/speech-setup"

// speechSetupIn is GET /api/v1/extensions/-/speech-setup in language l, decoded strictly.
func speechSetupIn(t *testing.T, mux http.Handler, l i18n.Lang, token string) extwire.SpeechSetup {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, speechSetupPath, nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept-Language", string(l))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("speech setup: %d %s", w.Code, w.Body)
	}
	var out extwire.SpeechSetup
	dec := json.NewDecoder(strings.NewReader(w.Body.String()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("speech setup: %v in %s", err, w.Body)
	}
	return out
}

// The compatibility GET answers readiness only and never emits a vendor offer, even with the built-in Volcengine
// extension present and meetings not ready (#41174). The write routes the offer's button used are gone.
func TestSpeechSetupReadinessOnly(t *testing.T) {
	h, _, choice := volcHub(t)
	mux := h.routes()
	tok := h.cfg.Token

	got := speechSetupIn(t, mux, i18n.En, tok)
	if got.Meetings.Offer != nil || got.Calls.Offer != nil {
		t.Fatalf("offers must always be nil: %+v", got)
	}
	if got.Meetings.Ready || got.Calls.Ready {
		t.Fatalf("nothing ready before the choice is ready: %+v", got)
	}

	choice.Ready = true
	got = speechSetupIn(t, mux, i18n.En, tok)
	if !got.Meetings.Ready || got.Meetings.Offer != nil || got.Calls.Offer != nil {
		t.Fatalf("ready choice: %+v", got)
	}

	// The retired setup write endpoints are no longer registered.
	for _, path := range []string{speechSetupPath + "/meetings", speechSetupPath + "/calls"} {
		if code, _ := call(t, mux, http.MethodPost, path, tok, `{}`); code != http.StatusNotFound {
			t.Fatalf("POST %s: want 404 after removal, got %d", path, code)
		}
	}
}

// Without an assistant that answers, meetings are not known to be ready and nothing is offered; the route is for full
// credentials only, so an extension token is refused whatever it was granted.
func TestSpeechSetupWithoutAssistantAndForExtensions(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	if got := speechSetupIn(t, mux, i18n.En, h.cfg.Token); got.Meetings.Ready || got.Meetings.Offer != nil ||
		got.Calls.Ready || got.Calls.Offer != nil {
		t.Fatalf("%+v", got)
	}
	for _, tok := range []string{
		h.extTokens.issue("speech-demo", "Speech Demo", []string{extension.ScopeNotify}),
		h.extTokens.issueAll("speech-demo", "Speech Demo"),
	} {
		if code, _ := call(t, mux, http.MethodGet, speechSetupPath, tok, ""); code != http.StatusForbidden && code != http.StatusUnauthorized {
			t.Fatalf("extension token: want it refused, got %d", code)
		}
	}
}
