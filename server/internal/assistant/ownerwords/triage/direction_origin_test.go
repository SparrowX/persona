package triage_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

type memDirectionSettings map[string]json.RawMessage

func (m memDirectionSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := m[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

type originReadFailureSettings struct{ memDirectionSettings }

func (s originReadFailureSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == "assistant.origins" {
		return false, errors.New("origin book unavailable")
	}
	return s.memDirectionSettings.Setting(ctx, key, out)
}

func TestLineOriginDirection(t *testing.T) {
	st := memDirectionSettings{
		"assistant": json.RawMessage(`{"main":"main-chat","leaders":["lead-a","lead-empty"]}`),
		"assistant.origins": json.RawMessage(`{
			"main-chat":{"machine_id":"server","origin":"user"},
			"side-chat":{"machine_id":"server","origin":"aside","ref":"main-chat"},
			"lead-empty":{"machine_id":"server","origin":"user"}
		}`),
		"assistant.directions": json.RawMessage(`{
			"lead-a":{"name":"Platform"},
			"lead-empty":{},
			"lead-ended":{"name":"Closed","ended_at":"2026-12-01T00:00:00Z"}
		}`),
		"assistant.direction_sessions": json.RawMessage(`{
			"[\"box\",\"filed-sess\"]":{"direction":"lead-a"},
			"[\"box\",\"coding-agent\"]":{"direction":"lead-a"},
			"[\"box\",\"filed-empty\"]":{"direction":"lead-empty"},
			"[\"box\",\"ended-sess\"]":{"direction":"lead-ended"}
		}`),
	}
	ctx := t.Context()

	// Utterance from a leader conversation propagates both origin and direction.
	origin, dir := triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel:   string(modapi.OwnerUtteranceChannelPersona),
		MachineID: "server",
		SessionID: "lead-a",
	})
	if origin != "lead-a" || dir != "lead-a" {
		t.Fatalf("leader utterance = (%q, %q), want (lead-a, lead-a)", origin, dir)
	}

	// The main conversation and a side chat are assistant origins through the origin book.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "server", SessionID: "main-chat",
	})
	if origin != "main-chat" || dir != "" {
		t.Fatalf("main utterance = (%q, %q), want (main-chat, \"\")", origin, dir)
	}
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "server", SessionID: "side-chat",
	})
	if origin != "side-chat" || dir != "" {
		t.Fatalf("side-chat utterance = (%q, %q), want (side-chat, \"\")", origin, dir)
	}

	// The owner's app uses the same channel for an ordinary coding Agent. It is not an assistant origin, but its
	// filed direction still applies.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "box", SessionID: "coding-agent",
	})
	if origin != "" || dir != "lead-a" {
		t.Fatalf("coding-Agent utterance = (%q, %q), want (\"\", lead-a)", origin, dir)
	}

	// A live leader with no display name still directs its own tasks and keeps its filed sessions.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "server", SessionID: "lead-empty",
	})
	if origin != "lead-empty" || dir != "lead-empty" {
		t.Fatalf("unnamed leader utterance = (%q, %q), want (lead-empty, lead-empty)", origin, dir)
	}
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelTerminal), MachineID: "box", SessionID: "filed-empty",
	})
	if origin != "" || dir != "lead-empty" {
		t.Fatalf("session filed under an unnamed direction = (%q, %q), want (\"\", lead-empty)", origin, dir)
	}

	// A filing under an ended direction stays unresolved.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelTerminal), MachineID: "box", SessionID: "ended-sess",
	})
	if origin != "" || dir != "" {
		t.Fatalf("ended-direction filing = (%q, %q), want (\"\", \"\")", origin, dir)
	}

	// Utterance from a filed terminal session propagates direction without inventing a Persona origin.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel:   string(modapi.OwnerUtteranceChannelTerminal),
		MachineID: "box",
		SessionID: "filed-sess",
	})
	if origin != "" || dir != "lead-a" {
		t.Fatalf("filed terminal utterance = (%q, %q), want (\"\", lead-a)", origin, dir)
	}

	// Unfiled standalone terminal utterance stays unassigned.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel:   string(modapi.OwnerUtteranceChannelTerminal),
		MachineID: "box",
		SessionID: "unfiled-sess",
	})
	if origin != "" || dir != "" {
		t.Fatalf("unfiled utterance = (%q, %q), want (\"\", \"\")", origin, dir)
	}
	// A terminal's local identifier can collide with a Persona leader ID.
	origin, dir = triage.LineOriginDirection(ctx, st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelTerminal), MachineID: "box", SessionID: "lead-a",
	})
	if origin != "" || dir != "" {
		t.Fatalf("terminal ID collision invented ownership: (%q, %q)", origin, dir)
	}

}

func TestLineOriginDirectionOriginReadFailureKeepsDirection(t *testing.T) {
	st := originReadFailureSettings{memDirectionSettings{
		"assistant":                    json.RawMessage(`{"main":"main-chat","leaders":["lead-a"]}`),
		"assistant.directions":         json.RawMessage(`{"lead-a":{"name":"Platform"}}`),
		"assistant.direction_sessions": json.RawMessage(`{"[\"box\",\"coding-agent\"]":{"direction":"lead-a"}}`),
	}}
	origin, dir := triage.LineOriginDirection(t.Context(), st, db.OwnerUtteranceRow{
		Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "box", SessionID: "coding-agent",
	})
	if origin != "" || dir != "lead-a" {
		t.Fatalf("origin read failure = (%q, %q), want (\"\", lead-a)", origin, dir)
	}
}

// Which conversations a line may come from, and which direction it goes to, while each of the settings it is read from
// cannot be read. The main and leader conversations here are not in the origin book, so only the assistant settings
// tell of them: that holds for a leader whose direction ended or has no record, and while the directions are unreadable.
func TestLineOriginDirectionForConversationsOnlyTheSettingsName(t *testing.T) {
	saved := memDirectionSettings{
		"assistant":         json.RawMessage(`{"main":"main-chat","leaders":["lead-live","lead-ended","lead-unrecorded"]}`),
		"assistant.origins": json.RawMessage(`{"side-chat":{"machine_id":"server","origin":"aside","ref":"main-chat"}}`),
		"assistant.directions": json.RawMessage(`{
			"lead-live":{"name":"Platform"},
			"lead-ended":{"name":"Closed","ended_at":"2026-12-01T00:00:00Z"}
		}`),
		"assistant.direction_sessions": json.RawMessage(`{"[\"server\",\"coding-agent\"]":{"direction":"lead-live"},"[\"server\",\"\"]":{"direction":"lead-live"}}`),
	}
	const notAnObject = `"not an object"`
	type want struct{ origin, direction string }
	for _, tc := range []struct {
		key, saved string // the setting that cannot be read, and what is saved there
		want       map[string]want
	}{
		{"", "", map[string]want{
			"main-chat": {"main-chat", ""}, "side-chat": {"side-chat", ""}, "coding-agent": {"", "lead-live"},
			"lead-live": {"lead-live", "lead-live"}, "lead-ended": {"lead-ended", ""}, "lead-unrecorded": {"lead-unrecorded", ""}, "": {},
		}},
		{"assistant", notAnObject, map[string]want{
			"main-chat": {}, "side-chat": {"side-chat", ""}, "coding-agent": {}, "lead-live": {}, "lead-ended": {}, "lead-unrecorded": {},
		}},
		// Read in part: the main conversation is decoded before the leaders fail, and still counts for nothing.
		{"assistant", `{"main":"main-chat","leaders":"lead-live"}`, map[string]want{
			"main-chat": {}, "side-chat": {"side-chat", ""}, "lead-live": {},
		}},
		{"assistant.origins", notAnObject, map[string]want{
			"main-chat": {"main-chat", ""}, "side-chat": {}, "coding-agent": {"", "lead-live"},
			"lead-live": {"lead-live", "lead-live"}, "lead-ended": {"lead-ended", ""}, "lead-unrecorded": {"lead-unrecorded", ""},
		}},
		{"assistant.directions", notAnObject, map[string]want{
			"main-chat": {"main-chat", ""}, "side-chat": {"side-chat", ""}, "coding-agent": {},
			"lead-live": {"lead-live", ""}, "lead-ended": {"lead-ended", ""}, "lead-unrecorded": {"lead-unrecorded", ""},
		}},
		{"assistant.directions", `{"lead-live":{"name":"Platform"},"lead-ended":7}`, map[string]want{
			"main-chat": {"main-chat", ""}, "coding-agent": {}, "lead-live": {"lead-live", ""},
		}},
		{"assistant.direction_sessions", notAnObject, map[string]want{
			"main-chat": {"main-chat", ""}, "side-chat": {"side-chat", ""}, "coding-agent": {},
			"lead-live": {"lead-live", ""}, "lead-ended": {"lead-ended", ""}, "lead-unrecorded": {"lead-unrecorded", ""},
		}},
	} {
		st := maps.Clone(saved)
		if tc.key != "" {
			st[tc.key] = json.RawMessage(tc.saved)
		}
		for session, want := range tc.want {
			line := db.OwnerUtteranceRow{Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "server", SessionID: session}
			if origin, dir := triage.LineOriginDirection(t.Context(), st, line); origin != want.origin || dir != want.direction {
				t.Errorf("%q saved as %q: a line from %q = (%q, %q), want (%q, %q)", tc.key, tc.saved, session, origin, dir, want.origin, want.direction)
			}
		}
	}
	line := db.OwnerUtteranceRow{Channel: string(modapi.OwnerUtteranceChannelPersona), MachineID: "server", SessionID: "main-chat"}
	if origin, dir := triage.LineOriginDirection(t.Context(), nil, line); origin != "" || dir != "" {
		t.Errorf("without a store: (%q, %q)", origin, dir)
	}
}

// The assistant settings name the leaders only. While they cannot be read, a batch still shows each task its direction.
func TestABatchNamesDirectionsWhileTheLeadersCannotBeRead(t *testing.T) {
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		return rows(`{"id":"` + in.Lines[0].ID + `","decision":"unsure","reason":"Test."}`)
	})
	now := time.Now()
	w.st.Tasks = []db.TriageTask{{ID: "todo_a", Title: "Plan the move", DirectionID: "dir-org", UpdatedAt: now, CreatedAt: now.Add(-time.Hour)}}
	w.st.Settings = map[string]json.RawMessage{
		"assistant":            json.RawMessage(`"not an object"`),
		"assistant.directions": json.RawMessage(`{"dir-org":{"name":"Organization"}}`),
	}
	w.run(t)
	w.st.Put(db.OwnerUtteranceRow{At: now.Add(-time.Minute).UTC(), Channel: db.UtteranceChannelTerminal, MachineID: "mac-1", SessionID: "agent-1",
		ItemID: "item-1", Text: "go on", Source: db.UtteranceSourceOwnerTyped, Evidence: []byte(`{"rule":"node_report"}`), Directory: "/work"})
	if _, err := w.t.Now(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := w.model.calls()
	if len(calls) != 1 || len(calls[0].in.Tasks) != 1 || calls[0].in.Tasks[0].Direction != "Organization" {
		t.Fatalf("the batch's tasks: %+v", calls)
	}
}
