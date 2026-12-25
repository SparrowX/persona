package turnread_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func testPageItems(all []proto.Item, turns, beforeSeq int) ([]proto.Item, bool) {
	before := all
	if beforeSeq > 0 {
		cut := 0
		for cut < len(all) && all[cut].Seq < beforeSeq {
			cut++
		}
		before = all[:cut]
	}
	if len(before) == 0 {
		return nil, false
	}
	want := max(1, min(turns, 10))
	minStart := max(0, len(before)-2000)
	seen := 0
	lastUser := -1
	start := minStart
	for i := len(before) - 1; i >= minStart; i-- {
		it := before[i]
		if it.Role == "user" && it.Kind == proto.KindText && it.ToolUseID == "" && !it.Queued && !it.Wake && it.Injected == nil {
			if lastUser < 0 {
				lastUser = i
			}
			if !strings.Contains(it.Text, `kind="supervise"`) {
				seen++
				if seen == want {
					start = i
					break
				}
			}
		}
	}
	if seen == 0 && lastUser >= 0 {
		start = lastUser
	}
	for start > 0 && before[start].Seq == before[start-1].Seq {
		start--
	}
	return slices.Clone(before[start:]), start > 0
}

func TestFetchLastTurnsNeutralServerRestartEndToEnd(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tDone := t0.Add(30 * time.Minute)
	tRestart := tDone.Add(10 * time.Minute)
	const convID = "11111111-2222-4333-8444-555555555555"
	const child1 = "22222222-3333-4444-8555-666666666666"
	const child2 = "33333333-4444-4555-8666-777777777777"
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart. If you want a subagent to continue working, it needs to be revived."

	mk := func(seq int, role, kind, text string, ts time.Time) proto.Item {
		return proto.Item{ID: fmt.Sprintf("%d@x#0", seq), Seq: seq, Role: role, Kind: kind, Text: text, TS: ts}
	}
	mkEnd := func(seq int, ts time.Time) proto.Item {
		return proto.Item{
			ID: fmt.Sprintf("%d@x#turn_duration", seq), Seq: seq, Role: "system", Kind: "turn_duration", TS: ts,
			TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"},
		}
	}
	mkRestart := func(seq int, ts time.Time) proto.Item {
		it := mk(seq, "system", proto.KindNotice, fullRestart, ts)
		it.Task = &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart}
		return it
	}
	appendCompact := func(items []proto.Item) []proto.Item {
		seq := items[len(items)-1].Seq + 1
		return append(slices.Clone(items),
			mk(seq, "system", proto.KindNotice, transcript.CompactNotice, tRestart),
			mkRestart(seq+1, tRestart),
			proto.Item{ID: fmt.Sprintf("%d@x#0", seq+2), Seq: seq + 2, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, Compact: &proto.Compact{PreTokens: 300000}, TS: tRestart},
		)
	}

	onePrompt := appendCompact([]proto.Item{
		mk(1, "user", proto.KindText, "Fix the parser.", t0),
		mk(2, "assistant", proto.KindText, "Fixed.", tDone),
		mkEnd(2, tDone),
	})
	twoPromptsSup := appendCompact([]proto.Item{
		mk(1, "user", proto.KindText, "Fix the parser.", t0),
		mk(2, "assistant", proto.KindText, "Fixed.", t0.Add(time.Minute)),
		mkEnd(2, t0.Add(time.Minute)),
		mk(3, "user", proto.KindText, "<persona-context kind=\"supervise\">{}</persona-context>\nPlease confirm.", tDone.Add(-time.Minute)),
		mk(4, "assistant", proto.KindText, "Confirmed.", tDone),
		mkEnd(4, tDone),
	})
	twoPromptsUser := appendCompact([]proto.Item{
		mk(1, "user", proto.KindText, "Fix the parser.", t0),
		mk(2, "assistant", proto.KindText, "Fixed.", t0.Add(time.Minute)),
		mkEnd(2, t0.Add(time.Minute)),
		mk(3, "user", proto.KindText, "Now fix the lexer.", tDone.Add(-time.Minute)),
		mk(4, "assistant", proto.KindText, "Lexer fixed.", tDone),
		mkEnd(4, tDone),
	})
	long2500 := []proto.Item{mk(1, "user", proto.KindText, "Long run.", t0)}
	for i := 0; i < 1250; i++ {
		seq := 2*i + 2
		at := t0.Add(time.Duration(i) * time.Second)
		long2500 = append(long2500,
			proto.Item{ID: fmt.Sprintf("%d@x#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: fmt.Sprintf("c%d", i), TS: at},
			proto.Item{ID: fmt.Sprintf("%d@x#0", seq+1), Seq: seq + 1, Role: "user", Kind: proto.KindToolResult, ToolUseID: fmt.Sprintf("c%d", i), Text: "ok", TS: at},
		)
	}
	long2500 = appendCompact(append(long2500, mk(2502, "assistant", proto.KindText, "Long run finished.", tDone), mkEnd(2502, tDone)))

	turn1TaskRunning := appendCompact([]proto.Item{
		mk(1, "user", proto.KindText, "Run build.", t0),
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1", TS: t0.Add(time.Second)},
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Tool is running as a background task with task id: " + convID + "/task-1", TS: t0.Add(2 * time.Second)},
		mk(4, "assistant", proto.KindText, "Build running.", t0.Add(time.Minute)),
		mkEnd(4, t0.Add(time.Minute)),
		mk(5, "user", proto.KindText, "Follow up.", tDone.Add(-time.Minute)),
		mk(6, "assistant", proto.KindText, "Follow up done.", tDone),
		mkEnd(6, tDone),
	})
	turn1AgentRunning := appendCompact([]proto.Item{
		mk(1, "user", proto.KindText, "Delegate.", t0),
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c1", TS: t0.Add(time.Second)},
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created the following subagent:\n{\"conversationId\":\"" + child1 + "\"}\nThe subagent will send you a message when it has completed.", TS: t0.Add(2 * time.Second)},
		mk(4, "assistant", proto.KindText, "Delegated.", t0.Add(time.Minute)),
		mkEnd(4, t0.Add(time.Minute)),
		mk(5, "user", proto.KindText, "Follow up.", tDone.Add(-time.Minute)),
		mk(6, "assistant", proto.KindText, "Follow up done.", tDone),
		mkEnd(6, tDone),
	})
	pluralBase := []proto.Item{
		mk(1, "user", proto.KindText, "Delegate two.", t0),
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c1", TS: t0.Add(time.Second)},
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created the following 2 subagents:\n[{\"conversationId\":\"" + child1 + "\"},{\"conversationId\":\"" + child2 + "\"}]\nThe subagents will send you a message when they have completed.", TS: t0.Add(2 * time.Second)},
		mk(4, "assistant", proto.KindText, "Both running.", t0.Add(time.Minute)),
		mkEnd(4, t0.Add(time.Minute)),
		{ID: "5@x#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: "Sub 1 done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child1}, TS: tDone.Add(-time.Minute)},
		mk(6, "assistant", proto.KindText, "One done.", tDone),
		mkEnd(6, tDone),
	}
	pluralOneRunning := appendCompact(pluralBase)
	pluralBothDone := appendCompact(append(slices.Clone(pluralBase),
		proto.Item{ID: "7@x#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: "Sub 2 done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child2}, TS: tDone.Add(time.Second)},
		mk(8, "assistant", proto.KindText, "Both done.", tDone.Add(2*time.Second)),
		mkEnd(8, tDone.Add(2*time.Second)),
	))

	baseRow := proto.Session{MachineID: "box", SessionID: "agy-1", Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tRestart}

	for _, tc := range []struct {
		name         string
		all          []proto.Item
		failBefore   bool
		partialEarly bool
		wantRefused  bool
		wantCalls    int32
	}{
		{"one_prompt_finished", onePrompt, false, false, false, 1},
		{"two_prompts_user_finished", twoPromptsUser, false, false, false, 2},
		{"two_prompts_supervisor_finished", twoPromptsSup, false, false, false, 1},
		{"long_2506_items_finished", long2500, false, false, false, 2},
		{"earlier_page_error_refused", twoPromptsUser, true, false, true, 2},
		{"earlier_page_partial_refused", twoPromptsUser, false, true, true, 2},
		{"turn1_bg_task_running_refused", turn1TaskRunning, false, false, true, 2},
		{"turn1_subagent_running_refused", turn1AgentRunning, false, false, true, 2},
		{"plural_subagents_one_running_refused", pluralOneRunning, false, false, true, 1},
		{"plural_subagents_both_reported_accepted", pluralBothDone, false, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			base := platformtest.NewBase(t)
			base.SetSessions("box", baseRow)
			base.HandleCalls(func(_ context.Context, _ string, method string, params any) (any, error) {
				if method != assistantwire.DeviceSessionItems {
					return nil, fmt.Errorf("unexpected method %s", method)
				}
				calls.Add(1)
				raw, _ := json.Marshal(params)
				var p struct {
					Turns     int `json:"turns"`
					BeforeSeq int `json:"before_seq"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.BeforeSeq > 0 && tc.failBefore {
					return nil, errors.New("earlier page unavailable")
				}
				items, hasMore := testPageItems(tc.all, p.Turns, p.BeforeSeq)
				return map[string]any{
					"items":    items,
					"has_more": hasMore,
					"history":  "h1",
					"partial":  p.BeforeSeq > 0 && tc.partialEarly,
				}, nil
			})

			_, items, err := turnread.FetchLastTurns(t.Context(), base, "box", "agy-1", 1)
			if err != nil {
				t.Fatalf("FetchLastTurns: %v", err)
			}
			if tc.wantCalls > 0 && calls.Load() != tc.wantCalls {
				t.Fatalf("RPC calls = %d, want %d", calls.Load(), tc.wantCalls)
			}
			endKey, endAt := "", time.Time{}
			for _, it := range tc.all {
				if it.Kind == "turn_duration" {
					endKey, endAt = it.ID, it.TS
				}
			}
			c := baseRow
			_, refused := roundbind.ReviewNoNewWork(t.Context(), tRestart, nil, time.Time{}, 0, nil, nil, time.Time{}, nil, false, time.Time{},
				false, true, false, true, true, "box", "agy-1", endKey, endAt, endAt, endAt.Add(time.Second), 0, false, 1,
				func(int) (string, string, time.Time) { return "box", "agy-1", t0.Add(-time.Minute) },
				func(context.Context, string) ([]proto.Session, map[string]bool, bool, error) {
					return []proto.Session{c}, nil, true, nil
				},
				func(string, string) (proto.Session, bool, error) { return c, true, nil },
				func(string) bool { return true }, func(string) (uint64, time.Time) { return 1, t0 }, func(string) int { return 0 },
				func(proto.Session) bool { return false }, func(proto.Session) bool { return false },
				func(_ []proto.Session, c proto.Session) bool {
					return taskapp.AgentSettled(c, false, time.Time{}, false)
				},
				func(proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool, bool) {
					k, e := transcript.LastTurnEndForSession(c, items)
					return items, true, k, e, k != "", false, k != "" && taskapp.TurnEndInterrupted(items), false
				},
				func(context.Context, string, string) ([]proto.Item, bool) { return items, true },
				func(rd func(context.Context, string, string) ([]proto.Item, bool)) bool {
					return taskapp.ResumedRoundStop(t.Context(), false, []int{0},
						func(int) (string, string, *time.Time) { return "box", "agy-1", nil }, rd,
						func(string, string) (proto.Session, bool, error) { return c, true, nil }, tRestart).Refuses()
				},
				func(proto.Session, string) (bool, roundbind.RoundStart) { return true, roundbind.RoundStart{} }, func() bool { return true })
			if refused != tc.wantRefused {
				t.Fatalf("%s: ReviewNoNewWork refused=%v, want %v (open=%v, tail=%d)", tc.name, refused, tc.wantRefused, transcript.HasOpenTurn(items), len(items))
			}
			if _, compactOK := roundbind.IsIdleCompactionListEdge(items, tRestart.Add(500*time.Millisecond), true, endKey); compactOK == tc.wantRefused {
				t.Fatalf("%s: IsIdleCompactionListEdge=%v, want %v", tc.name, compactOK, !tc.wantRefused)
			}
		})
	}
}

func TestFetchLastTurnsRejectsPartialOrFallbackPages(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tDone := t0.Add(5 * time.Minute)
	tRestart := tDone.Add(time.Minute)
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart."
	restartItem := proto.Item{
		ID: "3@x#0", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
		Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart},
	}
	onePrompt := []proto.Item{
		{ID: "1@x#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix.", TS: t0},
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Fixed.", TS: tDone},
		{ID: "2@x#turn_duration", Seq: 2, Role: "system", Kind: "turn_duration", TS: tDone, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
		restartItem,
	}
	twoPromptsTail := []proto.Item{
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Follow up.", TS: tDone.Add(-time.Minute)},
		{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Done.", TS: tDone},
		{ID: "4@x#turn_duration", Seq: 4, Role: "system", Kind: "turn_duration", TS: tDone, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
		{ID: "5@x#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
			Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart}},
	}
	twoPromptsEarlier := []proto.Item{
		{ID: "1@x#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Start.", TS: t0},
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "First done.", TS: t0.Add(time.Minute)},
		{ID: "2@x#turn_duration", Seq: 2, Role: "system", Kind: "turn_duration", TS: t0.Add(time.Minute), TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
	}

	for _, tc := range []struct {
		name             string
		firstPartial     bool
		firstFallback    bool
		backfillFallback bool
	}{
		{"first_page_partial", true, false, false},
		{"first_page_fallback", false, true, false},
		{"backfill_page_fallback", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			base.SetSessions("box", proto.Session{
				MachineID: "box", SessionID: "agy-1", Agent: "agy",
				Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tRestart,
			})
			base.HandleCalls(func(_ context.Context, _ string, method string, params any) (any, error) {
				if method != assistantwire.DeviceSessionItems {
					return nil, fmt.Errorf("unexpected method %s", method)
				}
				raw, _ := json.Marshal(params)
				var p struct {
					BeforeSeq int `json:"before_seq"`
				}
				_ = json.Unmarshal(raw, &p)
				if tc.backfillFallback {
					if p.BeforeSeq > 0 {
						return map[string]any{"items": twoPromptsEarlier, "has_more": false, "history": "h1", "fallback": true}, nil
					}
					return map[string]any{"items": twoPromptsTail, "has_more": true, "history": "h1"}, nil
				}
				return map[string]any{
					"items":    onePrompt,
					"has_more": false,
					"history":  "h1",
					"partial":  tc.firstPartial,
					"fallback": tc.firstFallback,
				}, nil
			})

			_, items, err := turnread.FetchLastTurns(t.Context(), base, "box", "agy-1", 1)
			if err != nil {
				t.Fatalf("FetchLastTurns: %v", err)
			}
			if !transcript.HasOpenTurn(items) {
				t.Fatalf("%s: restart notice must NOT be dropped on partial/fallback page (items=%d)", tc.name, len(items))
			}
		})
	}
}
