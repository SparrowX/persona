package recordingwire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestExplainerToggleAndPrivateAskJSONCompatibility(t *testing.T) {
	// Zero ExplainerConfig omits "enabled" via omitzero.
	raw, err := json.Marshal(ExplainerConfig{Context: "Systems"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"enabled"`) {
		t.Fatalf("unset ExplainerToggle should be omitted: %s", raw)
	}

	// Set false/true encode as literal JSON booleans and round-trip cleanly.
	for _, want := range []bool{false, true} {
		cfg := ExplainerConfig{Enabled: ExplainerToggleOf(want)}
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var got ExplainerConfig
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("unmarshal %s: %v", b, err)
		}
		if !got.Enabled.Set() || got.Enabled.Bool() != want {
			t.Fatalf("roundtrip %v got %+v from %s", want, got, b)
		}
	}

	// PrivateAsk omits zero AnsweredAt and round-trips closed enums and main_chat conversation ref.
	pa := PrivateAsk{
		ID:           "ask-1",
		Question:     "What is Raft?",
		Mode:         PrivateAskModeMainChat,
		State:        PrivateAskStateAnswered,
		Conversation: &SessionRef{MachineID: "m1", SessionID: "s1"},
		ClientMsgID:  "just-me-ask-1",
		AskedAt:      time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
	}
	if !pa.Mode.Valid() || !pa.State.Valid() || !pa.Error.Valid() {
		t.Fatalf("expected valid enums: %+v", pa)
	}
	b, err := json.Marshal(pa)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"answered_at"`) {
		t.Fatalf("zero AnsweredAt should be omitted: %s", b)
	}
	if !strings.Contains(string(b), `"conversation":{"machine_id":"m1","session_id":"s1"}`) || !strings.Contains(string(b), `"client_msg_id":"just-me-ask-1"`) {
		t.Fatalf("missing conversation coordinates in %s", b)
	}
}
