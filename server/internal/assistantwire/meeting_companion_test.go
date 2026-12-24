package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMeetingCompanionSettingsJSONCompatibility(t *testing.T) {
	// Zero settings omit unset toggles and mode.
	raw, err := json.Marshal(MeetingCompanionSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("zero settings marshaled as %s, want {}", raw)
	}

	// Persisted JSON booleans from existing hubs unmarshal cleanly into CompanionToggle.
	input := `{"meeting_live_explainer":true,"meeting_private_ask_enabled":false,"meeting_private_ask_mode":"main_chat"}`
	var got MeetingCompanionSettings
	if err := json.Unmarshal([]byte(input), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !got.MeetingLiveExplainer.Set() || !got.MeetingLiveExplainer.Bool() {
		t.Fatalf("MeetingLiveExplainer = %v", got.MeetingLiveExplainer)
	}
	if !got.MeetingPrivateAskEnabled.Set() || got.MeetingPrivateAskEnabled.Bool() {
		t.Fatalf("MeetingPrivateAskEnabled = %v", got.MeetingPrivateAskEnabled)
	}
	if got.MeetingPrivateAskMode != PrivateAskModeMainChat || !got.MeetingPrivateAskMode.Valid() {
		t.Fatalf("MeetingPrivateAskMode = %q", got.MeetingPrivateAskMode)
	}

	out, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"meeting_live_explainer":true`) ||
		!strings.Contains(string(out), `"meeting_private_ask_enabled":false`) ||
		!strings.Contains(string(out), `"meeting_private_ask_mode":"main_chat"`) {
		t.Fatalf("roundtrip mismatch: %s", out)
	}
}
