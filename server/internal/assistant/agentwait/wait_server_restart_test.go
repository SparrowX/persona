package agentwait

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWaitIgnoresNeutralServerRestartAndRefusesInterruptedSubagent(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tReply := t0.Add(5 * time.Minute)
	tRestart := tReply.Add(time.Minute)
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart."
	const childID = "22222222-3333-4444-8555-666666666666"

	restartItem := proto.Item{
		ID: "r1", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
		Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart},
	}

	runCase := func(t *testing.T, earlierPage []proto.Item) *Result {
		t.Helper()
		base := platformtest.NewBase(t)
		base.SetWebBase("https://persona.example/")
		base.SetSessions("box", proto.Session{
			MachineID: "box", SessionID: "agy-1", Agent: "agy",
			Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tRestart,
		})
		base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method != assistantwire.DeviceSessionItems {
				return map[string]any{}, nil
			}
			raw, _ := json.Marshal(params)
			var p struct {
				BeforeSeq int `json:"before_seq"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.BeforeSeq > 0 {
				return map[string]any{"items": earlierPage, "has_more": false, "history": "h1"}, nil
			}
			return map[string]any{
				"items": []proto.Item{
					{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Follow up.", ClientMsgID: "msg-2", TS: tReply.Add(-time.Minute)},
					{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "All fixed.", TS: tReply},
					{ID: "d2", Seq: 4, Role: "system", Kind: "turn_duration", TS: tReply, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
					restartItem,
				},
				"has_more": true,
				"history":  "h1",
			}, nil
		})
		_, res := Wait(t.Context(), base, "receipt", "msg-2", 50*time.Millisecond, time.Millisecond,
			func(context.Context) (string, string, error) { return "box", "agy-1", nil }, noSummary(t))
		return res
	}

	// 1. Earlier turn had no running work -> restart notice is neutral -> Wait observes "completed".
	res := runCase(t, []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "First task.", TS: t0},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Done.", TS: t0.Add(time.Minute)},
		{ID: "d1", Seq: 2, Role: "system", Kind: "turn_duration", TS: t0.Add(time.Minute)},
	})
	if res == nil || res.State != "completed" || res.Reply != "All fixed." {
		t.Fatalf("neutral restart wait result = %+v, want state=completed reply=%q", res, "All fixed.")
	}

	// 2. Earlier turn launched a sub-agent that never reported -> restart notice kept -> Wait does NOT report completed.
	resBlocked := runCase(t, []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Delegate.", TS: t0},
		{ID: "t1", Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c1", TS: t0.Add(time.Second)},
		{ID: "tr1", Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1",
			Text: "Created the following subagent:\n{\"conversationId\":\"" + childID + "\"}\nThe subagent will send you a message when it has completed.", TS: t0.Add(2 * time.Second)},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Working.", TS: t0.Add(time.Minute)},
		{ID: "d1", Seq: 2, Role: "system", Kind: "turn_duration", TS: t0.Add(time.Minute)},
	})
	if resBlocked != nil && resBlocked.State == "completed" {
		t.Fatalf("interrupted Turn-1 sub-agent must not report completed: %+v", resBlocked)
	}
}

func TestWaitKeepsRestartNoticeOnPartialOrFallbackPage(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tReply := t0.Add(5 * time.Minute)
	tRestart := tReply.Add(time.Minute)
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart."
	restartItem := proto.Item{
		ID: "r1", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
		Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart},
	}

	for _, tc := range []struct {
		name     string
		partial  bool
		fallback bool
	}{
		{"first_page_partial", true, false},
		{"first_page_fallback", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			base.SetWebBase("https://persona.example/")
			base.SetSessions("box", proto.Session{
				MachineID: "box", SessionID: "agy-1", Agent: "agy",
				Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tRestart,
			})
			base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
				if method != assistantwire.DeviceSessionItems {
					return map[string]any{}, nil
				}
				return map[string]any{
					"items": []proto.Item{
						{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run.", ClientMsgID: "msg-1", TS: t0},
						{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Done.", TS: tReply},
						{ID: "d1", Seq: 2, Role: "system", Kind: "turn_duration", TS: tReply, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
						restartItem,
					},
					"has_more": false,
					"history":  "h1",
					"partial":  tc.partial,
					"fallback": tc.fallback,
				}, nil
			})
			_, res := Wait(t.Context(), base, "receipt", "msg-1", 50*time.Millisecond, time.Millisecond,
				func(context.Context) (string, string, error) { return "box", "agy-1", nil }, noSummary(t))
			if res != nil && res.State == "completed" {
				t.Fatalf("%s: partial/fallback first page must keep restart notice and not report completed: %+v", tc.name, res)
			}
		})
	}
}
