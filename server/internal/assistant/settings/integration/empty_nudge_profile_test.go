package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// PUT/PATCH /api/v1/assistant must copy the two empty-turn nudge settings and validate the budget 1..5.
func TestEmptyTurnNudgeProfileSettingsAPI(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})
	s := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf,
	})
	request := func(method, body string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, "assistant")
		r.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status %d body %s, want %d", method, body, w.Code, w.Body.String(), want)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	out := request(http.MethodPut, `{"empty_turn_nudge":false,"empty_turn_nudge_max_attempts":4}`, http.StatusOK)
	if out["empty_turn_nudge"] != false || out["empty_turn_nudge_max_attempts"].(float64) != 4 {
		t.Fatalf("PUT response = %v, want the nudge settings", out)
	}
	var persisted struct {
		EmptyTurnNudge            *bool `json:"empty_turn_nudge"`
		EmptyTurnNudgeMaxAttempts *int  `json:"empty_turn_nudge_max_attempts"`
	}
	if _, err := store.Setting(t.Context(), "assistant", &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.EmptyTurnNudge == nil || *persisted.EmptyTurnNudge ||
		persisted.EmptyTurnNudgeMaxAttempts == nil || *persisted.EmptyTurnNudgeMaxAttempts != 4 {
		t.Fatalf("persisted = %+v, want false / 4", persisted)
	}
	request(http.MethodPatch, `{"empty_turn_nudge_max_attempts":9}`, http.StatusBadRequest)
	request(http.MethodPatch, `{"empty_turn_nudge_max_attempts":0}`, http.StatusBadRequest)
	request(http.MethodPatch, `{"empty_turn_nudge_max_attempts":5}`, http.StatusOK)
	if _, err := store.Setting(t.Context(), "assistant", &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.EmptyTurnNudgeMaxAttempts == nil || *persisted.EmptyTurnNudgeMaxAttempts != 5 {
		t.Fatalf("after PATCH persisted = %+v, want 5", persisted)
	}
}
