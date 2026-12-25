package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMeetingCompanionBooleanTogglesSupportBatchWrite(t *testing.T) {
	ctx := t.Context()
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "main-1", "machine_id": "server"}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})

	const batch = `{"action":"batch","changes":[
		{"action":"set","key":"assistant.meeting_live_explainer","value":true},
		{"action":"set","key":"assistant.meeting_private_ask_enabled","value":false}
	]}`
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, s, "main-1", json.RawMessage(batch)) }()

	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, true)
	got := toolResultText(<-done)
	if !strings.Contains(got, "Applied 2 setting changes") || strings.Contains(got, "requires a separate settings call") {
		t.Fatalf("unexpected batch result: %s", got)
	}

	var saved settings.MeetingCompanionSettings
	found, err := store.Setting(ctx, settings.ProfileKey, &saved)
	if err != nil || !found {
		t.Fatalf("read saved settings: found=%v err=%v", found, err)
	}
	if !settings.MeetingLiveExplainerOn(saved) {
		t.Fatalf("meeting_live_explainer was not applied in batch: %+v", saved)
	}
	if settings.MeetingPrivateAskEnabled(saved) {
		t.Fatalf("meeting_private_ask_enabled=false was not applied in batch: %+v", saved)
	}
}
