package schedule

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduleStateSetDescriptionSeparatesRunKeyFromScheduleRunID(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		description := prompts.Tool("schedule_state_set", lang).Description
		for _, want := range []string{"32-hex", "run_key", "schedule_run_id", "run_..."} {
			if !strings.Contains(description, want) {
				t.Errorf("schedule_state_set/%s description does not mention %q", lang, want)
			}
		}
	}
}

func TestClassifyTaskStateKeyNeverCarriesTheKey(t *testing.T) {
	tests := []struct {
		name       string
		key        string
		runPrefix  bool
		hex32      bool
		lengthBand string
	}{
		{name: "empty", key: "", lengthBand: "0"},
		{name: "short prefix", key: "abc", lengthBand: "1_16"},
		{name: "prefix of a run key", key: "01234567", lengthBand: "1_16"},
		{name: "run id", key: "run_synthetic_not_a_run_key", runPrefix: true, lengthBand: "17_31"},
		{name: "run id with surrounding space", key: "  RUN_synthetic  ", runPrefix: true, lengthBand: "17_31"},
		{name: "valid hex32", key: strings.Repeat("a", 32), hex32: true, lengthBand: "32"},
		{name: "upper hex32", key: strings.Repeat("A", 32), hex32: true, lengthBand: "32"},
		{name: "non-hex at 32", key: strings.Repeat("a", 31) + "g", lengthBand: "32"},
		{name: "longer hex", key: strings.Repeat("a", 64), lengthBand: "33_64"},
		{name: "very long", key: strings.Repeat("a", 65), lengthBand: "65_plus"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyTaskStateKey(tc.key)
			if got.runPrefix != tc.runPrefix || got.hex32 != tc.hex32 || got.length != tc.lengthBand {
				t.Fatalf("classifyTaskStateKey() = %+v, want runPrefix=%t hex32=%t length=%s",
					got, tc.runPrefix, tc.hex32, tc.lengthBand)
			}
		})
	}
}

func TestScheduleStateSetRunIDPrefixGetsSpecificErrorWithoutAlias(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	const supplied = "run_synthetic_not_a_run_key"
	args := stateSetArgs(supplied, "cursor")

	_, err := s.ToolScheduleStateSet(t.Context(), "server", "scheduled", args)
	if err == nil {
		t.Fatal("a schedule run ID was accepted as a run key")
	}
	message := err.Error()
	for _, want := range []string{"32-hex", "run_key", "schedule_run_id", "run_..."} {
		if !strings.Contains(message, want) {
			t.Errorf("error %q does not mention %q", message, want)
		}
	}
	if strings.Contains(message, supplied) {
		t.Fatalf("the error echoed the supplied key: %s", message)
	}

	logs := taskStateLogs(s)
	for _, want := range []string{
		"reason=run_id_instead_of_run_key",
		"run_key_run_prefix=true",
		"run_key_hex32=false",
		"run_key_length=17_31",
		"history_read=false",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("rejection log does not contain %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, supplied) {
		t.Fatalf("the rejection log echoed the supplied key:\n%s", logs)
	}

	s.sched.Mu.Lock()
	_, exists := s.sched.StateDrafts[supplied]
	s.sched.Mu.Unlock()
	if exists {
		t.Fatal("the rejected run ID opened or changed a state draft")
	}
}

func TestScheduleStateSetRejectionLogsWindowCoverageAndRedactsKey(t *testing.T) {
	node := newFakeHubL4().withMachine()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "ordinary conversation text"})
	node.setPageCoverage(true, true, false)
	s := newStorelessL4(t, node)
	key := strings.Repeat("a", 32)

	_, err := s.ToolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(key, "cursor"))
	if err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("unexpected error: %v", err)
	}
	logs := taskStateLogs(s)
	for _, want := range []string{
		"reason=run_key_not_current",
		"run_key_run_prefix=false",
		"run_key_hex32=true",
		"run_key_length=32",
		"history_read=true",
		"history_items=1",
		"history_has_more=true",
		"history_partial=true",
		"history_fallback=false",
		"prompt_found=false",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("rejection log does not contain %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, key) {
		t.Fatalf("the rejection log echoed the 32-hex key:\n%s", logs)
	}
}

func TestScheduleStateSetUnreadableHistoryIsDistinctInLogs(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := strings.Repeat("a", 32)

	_, err := s.ToolScheduleStateSet(t.Context(), "offline", "scheduled", stateSetArgs(key, "cursor"))
	if err == nil || !strings.Contains(err.Error(), "could not read the current scheduled turn") {
		t.Fatalf("unexpected error: %v", err)
	}
	logs := taskStateLogs(s)
	for _, want := range []string{
		"reason=history_unreadable",
		"history_read=false",
		"history_items=0",
		"prompt_found=false",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("rejection log does not contain %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, key) {
		t.Fatalf("the rejection log echoed the key:\n%s", logs)
	}
}

func TestScheduleStateSetMissingDraftLogsFoundPrompt(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := strings.Repeat("a", 32)
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})

	_, err := s.ToolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(key, "cursor"))
	if err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
		t.Fatalf("unexpected error: %v", err)
	}
	logs := taskStateLogs(s)
	for _, want := range []string{"reason=draft_missing", "history_read=true", "prompt_found=true"} {
		if !strings.Contains(logs, want) {
			t.Errorf("rejection log does not contain %q:\n%s", want, logs)
		}
	}
}

func TestScheduleStateSetValidHex32KeyStillStages(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})

	result, err := s.ToolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(key, "new cursor"))
	if err != nil || !strings.Contains(result, "not yet saved") {
		t.Fatalf("valid run key was refused: %q, %v", result, err)
	}
	if logs := taskStateLogs(s); strings.Contains(logs, "schedule_state_set rejected") {
		t.Fatalf("successful staging wrote a rejection log:\n%s", logs)
	}
	s.sched.Mu.Lock()
	draft, ok := s.sched.StateDrafts[key]
	s.sched.Mu.Unlock()
	if !ok || draft.Text != "new cursor" || draft.Machine != "server" || draft.Session != "scheduled" {
		t.Fatalf("staged draft = %+v, present=%t", draft, ok)
	}
}

func TestScheduleStateSetMismatchedRunKeyExplainsCopyFromPrompt(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})

	// A one-character typo keeps the key's length and hex shape, so only the prompt match can tell it apart.
	wrong := key[:len(key)-1]
	if key[len(key)-1] == '0' {
		wrong += "1"
	} else {
		wrong += "0"
	}
	_, err := s.ToolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(wrong, "cursor"))
	if err == nil {
		t.Fatal("a mistyped run key was accepted")
	}
	msg := err.Error()
	for _, want := range []string{
		"the run key must come from the current scheduled turn",
		"an active scheduled prompt exists in this conversation",
		"does not match",
		"check for typos",
		"copy the exact run_key verbatim from the latest scheduled prompt",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("mismatch error %q does not contain %q", msg, want)
		}
	}
	for _, leaked := range []string{key, key[:8], key[len(key)-8:], wrong} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("mismatch error echoed a key fragment %q: %s", leaked, msg)
		}
	}
	if logs := taskStateLogs(s); strings.Contains(logs, key) || strings.Contains(logs, wrong) ||
		!strings.Contains(logs, "reason=run_key_mismatch") {
		t.Fatalf("rejection log leaked the key or missed the mismatch reason:\n%s", logs)
	}

	// A prefix of the real key is the same mismatch, and must not echo the prefix either.
	_, err = s.ToolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(key[:8], "cursor"))
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("prefix key should be reported as a mismatch: %v", err)
	}
	if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), key[:8]) {
		t.Fatalf("prefix mismatch error echoed the key: %v", err)
	}
}

func TestScheduleStateSetNoScheduledPromptKeepsStaleTurnGuidance(t *testing.T) {
	node := newFakeHubL4().withMachine()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "ordinary conversation text"})
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()

	_, err := s.ToolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(key, "cursor"))
	if err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a history without a scheduled prompt must not claim a key mismatch: %v", err)
	}
	if !strings.Contains(taskStateLogs(s), "reason=run_key_not_current") {
		t.Fatalf("expected the generic not-current log reason:\n%s", taskStateLogs(s))
	}
}

func taskStateLogs(c *Component) string {
	h, ok := c.host.(*hostL4)
	if !ok {
		return ""
	}
	return strings.Join(h.FakeBase.Logs(), "\n")
}
