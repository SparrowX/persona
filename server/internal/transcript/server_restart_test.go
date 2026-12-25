package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// pageTranscript mirrors runtime-sdk page(all, {turns, before_seq, limit: 2000}) for realistic
// turns: 1 and before_seq pagination tests.
func pageTranscript(all []proto.Item, turns, beforeSeq, maxItems int) (items []proto.Item, hasMore bool) {
	if maxItems <= 0 {
		maxItems = 2000
	}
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
	minStart := max(0, len(before)-maxItems)
	seen := 0
	lastUser := -1
	start := minStart
	isPagePrompt := func(it proto.Item) bool {
		if it.Role != "user" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) || it.ToolUseID != "" || it.Queued || it.Wake || it.Injected != nil {
			return false
		}
		// Match runtime-sdk isPagePrompt: automated <persona-context kind="supervise"> is not a user page prompt.
		return !strings.Contains(it.Text, `kind="supervise"`)
	}
	for i := len(before) - 1; i >= minStart; i-- {
		it := before[i]
		if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) &&
			!(i > 0 && before[i-1].Role == "user" && (before[i-1].Kind == proto.KindText || before[i-1].Kind == proto.KindImage) && before[i-1].Seq == it.Seq) {
			if lastUser < 0 && it.ToolUseID == "" {
				lastUser = i
			}
			if isPagePrompt(it) {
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

func TestResolveNeutralServerRestartPaged(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tDone := t0.Add(30 * time.Minute)
	tRestart := tDone.Add(10 * time.Minute)
	const convID = "11111111-2222-4333-8444-555555555555"
	const child1 = "22222222-3333-4444-8555-666666666666"
	const child2 = "33333333-4444-4555-8666-777777777777"
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart. If you want a subagent to continue working, it needs to be revived."
	const bgOnlyRestart = "All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically."

	mkItem := func(seq int, role, kind, text string, ts time.Time) proto.Item {
		return proto.Item{ID: fmt.Sprintf("%d@x#0", seq), Seq: seq, Role: role, Kind: kind, Text: text, TS: ts}
	}
	mkEnd := func(seq int, ts time.Time) proto.Item {
		return proto.Item{
			ID: fmt.Sprintf("%d@x#turn_duration", seq), Seq: seq, Role: "system", Kind: "turn_duration", TS: ts,
			TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"},
		}
	}
	mkRestart := func(seq int, text string, ts time.Time) proto.Item {
		detail := text
		if !strings.HasPrefix(text, "[Notice]") {
			detail = "[Notice] " + text
		}
		it := mkItem(seq, "system", proto.KindNotice, text, ts)
		it.Task = &proto.TaskNote{Kind: "task", Status: "", Title: text, Detail: detail}
		return it
	}
	appendCompact := func(items []proto.Item, restartText string) []proto.Item {
		seq := items[len(items)-1].Seq + 1
		return append(slices.Clone(items),
			mkItem(seq, "system", proto.KindNotice, CompactNotice, tRestart),
			mkRestart(seq+1, restartText, tRestart),
			proto.Item{ID: fmt.Sprintf("%d@x#0", seq+2), Seq: seq + 2, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, Compact: &proto.Compact{PreTokens: 300000}, TS: tRestart},
		)
	}
	mkPluralLaunch := func(header string, body any) []proto.Item {
		raw, _ := json.Marshal(body)
		return []proto.Item{
			mkItem(1, "user", proto.KindText, "Delegate two audits.", t0),
			{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "call-1", TS: t0.Add(time.Second)},
			{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1",
				Text: fmt.Sprintf("Created At: %s\nCompleted At: %s\n%s\n%s\nThe subagents will send you a message when they have completed.", t0.Format(time.RFC3339), t0.Add(2*time.Second).Format(time.RFC3339), header, string(raw)),
				TS:   t0.Add(2 * time.Second)},
			mkItem(4, "assistant", proto.KindText, "Both sub-agents are working.", t0.Add(3*time.Second)),
			mkEnd(4, t0.Add(3*time.Second)),
			{ID: "5@x#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: "Subagent done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child1}, TS: t0.Add(time.Minute)},
			mkItem(6, "assistant", proto.KindText, "First done, waiting for second.", tDone),
			mkEnd(6, tDone),
		}
	}

	// Build >2,000-item single-prompt session (2,506 items total).
	long2500 := []proto.Item{mkItem(1, "user", proto.KindText, "Run long work.", t0)}
	for i := 0; i < 1250; i++ {
		seq := 2*i + 2
		at := t0.Add(time.Duration(i) * time.Second)
		long2500 = append(long2500,
			proto.Item{ID: fmt.Sprintf("%d@x#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: fmt.Sprintf("c%d", i), TS: at},
			proto.Item{ID: fmt.Sprintf("%d@x#0", seq+1), Seq: seq + 1, Role: "user", Kind: proto.KindToolResult, ToolUseID: fmt.Sprintf("c%d", i), Text: "ok", TS: at},
		)
	}
	long2500 = append(long2500, mkItem(2502, "assistant", proto.KindText, "Long job finished.", tDone), mkEnd(2502, tDone))
	long2500 = appendCompact(long2500, fullRestart)

	// 2-prompt finished sessions (user second prompt and supervisor second prompt).
	twoPromptsUser := appendCompact([]proto.Item{
		mkItem(1, "user", proto.KindText, "Fix the parser.", t0),
		mkItem(2, "assistant", proto.KindText, "Fixed.", t0.Add(time.Minute)),
		mkEnd(2, t0.Add(time.Minute)),
		mkItem(3, "user", proto.KindText, "Now fix the lexer.", tDone.Add(-time.Minute)),
		mkItem(4, "assistant", proto.KindText, "Lexer fixed.", tDone),
		mkEnd(4, tDone),
	}, fullRestart)

	twoPromptsSup := appendCompact([]proto.Item{
		mkItem(1, "user", proto.KindText, "Fix the parser.", t0),
		mkItem(2, "assistant", proto.KindText, "Fixed.", t0.Add(time.Minute)),
		mkEnd(2, t0.Add(time.Minute)),
		mkItem(3, "user", proto.KindText, "<persona-context kind=\"supervise\">{}</persona-context>\nPlease report status.", tDone.Add(-time.Minute)),
		mkItem(4, "assistant", proto.KindText, "All done.", tDone),
		mkEnd(4, tDone),
	}, fullRestart)

	// 2-prompt sessions where Turn 1 launched a background task or sub-agent still running at restart after Turn 2.
	turn1TaskRunning := appendCompact([]proto.Item{
		mkItem(1, "user", proto.KindText, "Run the build.", t0),
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1", TS: t0.Add(time.Second)},
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created At: 2026-12-20T11:00:02Z\nTool is running as a background task with task id: " + convID + "/task-1\nTask Description: build", TS: t0.Add(2 * time.Second)},
		mkItem(4, "assistant", proto.KindText, "Build running in background.", t0.Add(time.Minute)),
		mkEnd(4, t0.Add(time.Minute)),
		mkItem(5, "user", proto.KindText, "Now fix the lexer.", tDone.Add(-time.Minute)),
		mkItem(6, "assistant", proto.KindText, "Lexer fixed.", tDone),
		mkEnd(6, tDone),
	}, fullRestart)

	turn1AgentRunning := appendCompact([]proto.Item{
		mkItem(1, "user", proto.KindText, "Delegate audit.", t0),
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c1", TS: t0.Add(time.Second)},
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created the following subagent:\n{\"conversationId\":\"" + child1 + "\"}\nThe subagent will send you a message when it has completed.", TS: t0.Add(2 * time.Second)},
		mkItem(4, "assistant", proto.KindText, "Sub-agent working.", t0.Add(time.Minute)),
		mkEnd(4, t0.Add(time.Minute)),
		mkItem(5, "user", proto.KindText, "Now fix the lexer.", tDone.Add(-time.Minute)),
		mkItem(6, "assistant", proto.KindText, "Lexer fixed.", tDone),
		mkEnd(6, tDone),
	}, fullRestart)

	twoSubagents := []map[string]string{{"conversationId": child1}, {"conversationId": child2}}
	pluralCountOneRunning := appendCompact(mkPluralLaunch("Created the following 2 subagents:", twoSubagents), fullRestart)
	pluralNoCountOneRunning := appendCompact(mkPluralLaunch("Created the following subagents:", twoSubagents), fullRestart)
	pluralBothReported := append(slices.Clone(mkPluralLaunch("Created the following 2 subagents:", twoSubagents)),
		proto.Item{ID: "7@x#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: "Subagent 2 done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child2}, TS: tDone.Add(time.Minute)},
		mkItem(8, "assistant", proto.KindText, "Both done.", tDone.Add(2*time.Minute)),
		mkEnd(8, tDone.Add(2*time.Minute)),
		mkRestart(9, fullRestart, tRestart),
	)
	pluralCutReceipt := func() []proto.Item {
		its := slices.Clone(pluralBothReported)
		its[2].FullSize = 50000 // receipt was clipped on page
		return its
	}()
	pluralCountMismatch := appendCompact(mkPluralLaunch("Created the following 2 subagents:", []map[string]string{{"conversationId": child1}}), fullRestart)

	// Mid-turn own kill followed by turn close 1s later and restart 2s later: must accept cleanly.
	ownKillAt := tDone.Add(-time.Second)
	ownKillRestartAt := tDone.Add(time.Second)
	ownKillRow := proto.Session{Agent: "agy", Status: proto.StatusDone}
	ownKillRow.SetBackgroundEnded([]proto.BackgroundTask{{
		ID: convID + "/task-1", Kind: proto.BackgroundTaskKindShell, Status: proto.BackgroundTaskStatusKilled, EndedAt: &ownKillAt,
	}})
	ownKillItems := []proto.Item{
		mkItem(1, "user", proto.KindText, "Start and stop task.", t0),
		{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "b", TS: t0.Add(time.Second)},
		{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b", Text: "Tool is running as a background task with task id: " + convID + "/task-1", TS: t0.Add(2 * time.Second)},
		{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "k", ToolInput: json.RawMessage(`{"Action":"kill","TaskId":"` + convID + `/task-1"}`), TS: ownKillAt},
		{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "k", Text: "Task killed.", TS: ownKillAt},
		mkItem(6, "assistant", proto.KindText, "Done.", tDone),
		mkEnd(6, tDone),
		mkRestart(7, fullRestart, ownKillRestartAt),
	}

	// Background-only restart with running background task from Turn 1 -> refused.
	turn1TaskBGOnly := appendCompact(turn1TaskRunning[:len(turn1TaskRunning)-3], bgOnlyRestart)

	for _, tc := range []struct {
		name            string
		all             []proto.Item
		row             *proto.Session
		failBackfill    bool
		historyMismatch bool
		maxPageItems    int
		wantOpen        bool
		wantClosed      bool
		wantCompactTail bool
		wantBackfills   int // -1 means don't assert exact count
	}{
		{
			name:            "one_prompt_finished_restart_no_compact",
			all:             []proto.Item{mkItem(1, "user", proto.KindText, "Fix.", t0), mkItem(2, "assistant", proto.KindText, "Fixed.", tDone), mkEnd(2, tDone), mkRestart(3, fullRestart, tRestart)},
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: false,
			wantBackfills:   0,
		},
		{
			name:            "one_prompt_finished_compact_restart",
			all:             appendCompact([]proto.Item{mkItem(1, "user", proto.KindText, "Fix.", t0), mkItem(2, "assistant", proto.KindText, "Fixed.", tDone), mkEnd(2, tDone)}, fullRestart),
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: true,
			wantBackfills:   0,
		},
		{
			name:            "two_prompts_user_finished_compact_restart",
			all:             twoPromptsUser,
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: true,
			wantBackfills:   1,
		},
		{
			name:            "two_prompts_supervisor_finished_compact_restart",
			all:             twoPromptsSup,
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: true,
			wantBackfills:   0, // supervisor prompt is not a user page prompt so turns:1 already starts at seq 1
		},
		{
			name:            "long_1prompt_2506_items_over_2000_page_cap",
			all:             long2500,
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: true,
			wantBackfills:   1,
		},
		{
			name:          "earlier_page_load_error_refuses",
			all:           twoPromptsUser,
			failBackfill:  true,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 1,
		},
		{
			name:            "earlier_page_history_mismatch_refuses",
			all:             twoPromptsUser,
			historyMismatch: true,
			wantOpen:        true,
			wantClosed:      false,
			wantBackfills:   1,
		},
		{
			name:          "earlier_page_limit_exceeded_refuses",
			all:           long2500,
			maxPageItems:  100, // 2506 items needs > MaxServerRestartBackfillPages (12) pages
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: MaxServerRestartBackfillPages,
		},
		{
			name:          "turn1_background_task_running_at_turn2_restart_refuses",
			all:           turn1TaskRunning,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 1,
		},
		{
			name:          "turn1_background_task_bgonly_restart_refuses",
			all:           turn1TaskBGOnly,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 1,
		},
		{
			name:          "turn1_subagent_running_at_turn2_restart_refuses",
			all:           turn1AgentRunning,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 1,
		},
		{
			name:          "plural_2_subagents_count_header_one_running_refuses",
			all:           pluralCountOneRunning,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 0,
		},
		{
			name:          "plural_2_subagents_nocount_header_one_running_refuses",
			all:           pluralNoCountOneRunning,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 0,
		},
		{
			name:            "plural_2_subagents_both_reported_accepts",
			all:             pluralBothReported,
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: false,
			wantBackfills:   0,
		},
		{
			name:          "plural_subagent_receipt_cut_refuses",
			all:           pluralCutReceipt,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 0,
		},
		{
			name:          "plural_subagent_count_mismatch_refuses",
			all:           pluralCountMismatch,
			wantOpen:      true,
			wantClosed:    false,
			wantBackfills: 0,
		},
		{
			name:            "own_kill_2s_before_restart_accepts_consistently",
			all:             ownKillItems,
			row:             &ownKillRow,
			wantOpen:        false,
			wantClosed:      true,
			wantCompactTail: false,
			wantBackfills:   0,
		},
		{
			name:          "no_restart_notice_makes_zero_backfills",
			all:           twoPromptsUser[:len(twoPromptsUser)-3],
			wantOpen:      false,
			wantClosed:    true,
			wantBackfills: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial, hasMore := pageTranscript(tc.all, 1, 0, tc.maxPageItems)
			backfills := 0
			resolved := ResolveNeutralServerRestart(context.Background(), initial, hasMore, "hist-1", tc.row,
				func(_ context.Context, beforeSeq int) ([]proto.Item, bool, string, error) {
					backfills++
					if tc.failBackfill {
						return nil, false, "", errors.New("node unreachable")
					}
					earlier, more := pageTranscript(tc.all, 10, beforeSeq, tc.maxPageItems)
					hist := "hist-1"
					if tc.historyMismatch {
						hist = "hist-rotated"
					}
					return earlier, more, hist, nil
				})
			if tc.wantBackfills >= 0 && backfills != tc.wantBackfills {
				t.Fatalf("backfills = %d, want %d (initial len=%d seq0=%d hasMore=%v)", backfills, tc.wantBackfills, len(initial), initial[0].Seq, hasMore)
			}
			if got := HasOpenTurn(resolved); got != tc.wantOpen {
				t.Fatalf("HasOpenTurn = %v, want %v", got, tc.wantOpen)
			}
			key, _ := LastTurnEnd(resolved)
			if (key != "") != tc.wantClosed {
				t.Fatalf("LastTurnEnd = %q (closed=%v), want closed=%v", key, key != "", tc.wantClosed)
			}
			if _, _, tail := CompactionTailNoticeAt(resolved); tail != tc.wantCompactTail {
				t.Fatalf("CompactionTailNoticeAt = %v, want %v", tail, tc.wantCompactTail)
			}
		})
	}
}

func TestSendMessageChildrenIncompleteReceiptFailsClosed(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tDone := t0.Add(10 * time.Minute)
	tRestart := tDone.Add(time.Minute)
	const child1 = "22222222-3333-4444-8555-666666666666"
	const child2 = "33333333-4444-4555-8666-777777777777"
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart."

	restartItem := proto.Item{
		ID: "r1", Seq: 9, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
		Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart},
	}

	// Base: child1 launched and completed, then parent sends to @children before turn ends and server restarts.
	buildTranscript := func(recipientArg string, receipt proto.Item, extraAfter ...proto.Item) []proto.Item {
		items := []proto.Item{
			{ID: "1@x#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run worker.", TS: t0},
			{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c1", TS: t0.Add(time.Second)},
			{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1",
				Text: "Created the following subagent:\n{\"conversationId\":\"" + child1 + "\"}\nThe subagent will send you a message when it has completed.", TS: t0.Add(2 * time.Second)},
			{ID: "4@x#0", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: "Subagent done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child1}, TS: t0.Add(time.Minute)},
			{ID: "5@x#0", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolName: "send_message", ToolUseID: "s1",
				ToolInput: json.RawMessage(fmt.Sprintf(`{"Recipient":%s,"Message":"resume"}`, recipientArg)), TS: t0.Add(2 * time.Minute)},
			receipt,
		}
		items = append(items, extraAfter...)
		items = append(items,
			proto.Item{ID: "8@x#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Sent resume.", TS: tDone},
			proto.Item{ID: "8@x#turn_duration", Seq: 8, Role: "system", Kind: "turn_duration", TS: tDone, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
			restartItem,
		)
		return items
	}

	for _, tc := range []struct {
		name      string
		recipient string
		receipt   proto.Item
		extra     []proto.Item
		wantOpen  bool
	}{
		{
			name:      "children_receipt_clipped_full_size_refuses",
			recipient: `"@children"`,
			receipt: proto.Item{
				ID: "6@x#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "s1",
				Text: "Message sent to 2 subagents: " + child1 + ", ...", FullSize: 30000, TS: t0.Add(3 * time.Minute),
			},
			wantOpen: true,
		},
		{
			name:      "children_receipt_truncated_notice_refuses",
			recipient: `"\"@children\""`,
			receipt: proto.Item{
				ID: "6@x#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "s1",
				Text: "The tool's output was truncated due to being too long.", TS: t0.Add(3 * time.Minute),
			},
			wantOpen: true,
		},
		{
			name:      "children_receipt_unparseable_refuses",
			recipient: `"@children"`,
			receipt: proto.Item{
				ID: "6@x#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "s1",
				Text: "Delivered to active children.", TS: t0.Add(3 * time.Minute),
			},
			wantOpen: true,
		},
		{
			name:      "children_receipt_count_short_refuses",
			recipient: `"@children"`,
			receipt: proto.Item{
				ID: "6@x#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "s1",
				Text: "Message sent to 2 subagents: " + child1 + ".", TS: t0.Add(3 * time.Minute),
			},
			extra: []proto.Item{
				{ID: "7@x#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: "Subagent 1 done again", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child1}, TS: t0.Add(4 * time.Minute)},
			},
			wantOpen: true,
		},
		{
			name:      "children_receipt_zero_delivered_accepts",
			recipient: `"@children"`,
			receipt: proto.Item{
				ID: "6@x#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "s1",
				Text: "Message sent to 0 subagents.", TS: t0.Add(3 * time.Minute),
			},
			wantOpen: false,
		},
		{
			name:      "children_receipt_complete_and_both_reported_accepts",
			recipient: `"@children"`,
			receipt: proto.Item{
				ID: "6@x#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "s1",
				Text: "Output:\nMessage sent to 2 subagents: " + child1 + ", " + child2 + ".", TS: t0.Add(3 * time.Minute),
			},
			extra: []proto.Item{
				{ID: "7a@x#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: "Subagent 1 done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child1}, TS: t0.Add(4 * time.Minute)},
				{ID: "7b@x#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: "Subagent 2 done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: child2}, TS: t0.Add(5 * time.Minute)},
			},
			wantOpen: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := buildTranscript(tc.recipient, tc.receipt, tc.extra...)
			resolved := ResolveNeutralServerRestart(context.Background(), items, false, "h1", nil, nil)
			if got := HasOpenTurn(resolved); got != tc.wantOpen {
				t.Fatalf("%s: HasOpenTurn = %v, want %v", tc.name, got, tc.wantOpen)
			}
		})
	}
}

func TestAgyShortTaskIDAndCortexStepStatus(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tDone := t0.Add(5 * time.Minute)
	tRestart := tDone.Add(time.Minute)
	const convID = "11111111-2222-4333-8444-555555555555"
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart."
	restartItem := proto.Item{
		ID: "7@x#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
		Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart},
	}

	buildTaskCase := func(toolCall, toolRes proto.Item) []proto.Item {
		return []proto.Item{
			{ID: "1@x#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run build.", TS: t0},
			{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "b1", TS: t0.Add(time.Second)},
			{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1",
				Text: "Created At: 2026-12-20T11:00:02Z\nTool is running as a background task with task id: " + convID + "/task-1\nTask Description: build", TS: t0.Add(2 * time.Second)},
			toolCall,
			toolRes,
			{ID: "6@x#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Build handled.", TS: tDone},
			{ID: "6@x#turn_duration", Seq: 6, Role: "system", Kind: "turn_duration", TS: tDone, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
			restartItem,
		}
	}

	for _, tc := range []struct {
		name     string
		call     proto.Item
		res      proto.Item
		wantOpen bool
	}{
		{
			name: "short_task_id_with_cortex_step_status_done_clears",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"status","TaskId":"task-1"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Created At: 2026-12-20T11:01:00Z\nCompleted At: 2026-12-20T11:01:00Z\nOutput:\nTask: task-1\nStatus: CORTEX_STEP_STATUS_DONE\nLogs:\nok", TS: t0.Add(time.Minute)},
			wantOpen: false,
		},
		{
			name: "short_task_id_kill_clears",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"\"kill\"","TaskId":"\"task-1\""}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task killed.", TS: t0.Add(time.Minute)},
			wantOpen: false,
		},
		{
			name: "short_task_id_with_cortex_step_status_running_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"status","TaskId":"task-1"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Output:\nTask: task-1\nStatus: CORTEX_STEP_STATUS_RUNNING\nLogs:\nworking", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_task_id_unrelated_bash_output_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"command":"cat plan/task-1.txt"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task: task-1\nStatus: done\n", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_task_id_unrelated_read_output_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"file_path":"plan.txt"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Output:\nTask: task-1\nStatus: completed\nOwner: me", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_task_id_status_mismatched_task_id_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"status","TaskId":"task-9"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task: task-1\nStatus: CORTEX_STEP_STATUS_DONE", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_task_id_kill_not_found_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"kill","TaskId":"task-1"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task task-1 not found.", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_task_id_kill_failure_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"kill","TaskId":"task-1"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Could not kill task-1: permission denied", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_task_id_kill_empty_output_refuses",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"kill","TaskId":"task-1"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "full_task_id_kill_not_found_keeps_main_behavior",
			call: proto.Item{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"kill","TaskId":"` + convID + `/task-1"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task " + convID + "/task-1 not found.", TS: t0.Add(time.Minute)},
			wantOpen: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := buildTaskCase(tc.call, tc.res)
			resolved := ResolveNeutralServerRestart(context.Background(), items, false, "h1", nil, nil)
			if got := HasOpenTurn(resolved); got != tc.wantOpen {
				t.Fatalf("%s: HasOpenTurn = %v, want %v", tc.name, got, tc.wantOpen)
			}
		})
	}
}

func TestAgyShortTaskIDAmbiguousAcrossConversations(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tDone := t0.Add(5 * time.Minute)
	tRestart := tDone.Add(time.Minute)
	const ownConv = "11111111-2222-4333-8444-555555555555"
	const otherConv = "99999999-2222-4333-8444-555555555555"
	const fullRestart = "All your subagents and background tasks have been stopped due to server restart."

	// Two conversations both launched task-2; ownConv/task-2 ended while otherConv/task-2 is still running.
	buildTwoConvCase := func(call, res proto.Item) []proto.Item {
		return []proto.Item{
			{ID: "1@x#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run tasks.", TS: t0},
			{ID: "2@x#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "b1", TS: t0.Add(time.Second)},
			{ID: "3@x#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1",
				Text: "Tool is running as a background task with task id: " + otherConv + "/task-2\nTask Description: build-other", TS: t0.Add(2 * time.Second)},
			{ID: "4@x#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "b2", TS: t0.Add(3 * time.Second)},
			{ID: "5@x#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b2",
				Text: "Tool is running as a background task with task id: " + ownConv + "/task-2\nTask Description: build-own", TS: t0.Add(4 * time.Second)},
			{ID: "6@x#0", Seq: 6, Role: "system", Kind: proto.KindNotice, Text: "done",
				Task: &proto.TaskNote{Kind: "task", TaskID: ownConv + "/task-2", Status: "completed"}, TS: t0.Add(30 * time.Second)},
			call,
			res,
			{ID: "9@x#0", Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "Checked.", TS: tDone},
			{ID: "9@x#turn_duration", Seq: 9, Role: "system", Kind: "turn_duration", TS: tDone, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
			{ID: "10@x#0", Seq: 10, Role: "system", Kind: proto.KindNotice, Text: fullRestart, TS: tRestart,
				Task: &proto.TaskNote{Kind: "task", Status: "", Title: fullRestart, Detail: "[Notice] " + fullRestart}},
		}
	}

	for _, tc := range []struct {
		name     string
		call     proto.Item
		res      proto.Item
		wantOpen bool
	}{
		{
			name: "short_status_after_one_ended_keeps_other_running_task",
			call: proto.Item{ID: "7@x#0", Seq: 7, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"status","TaskId":"task-2"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "8@x#0", Seq: 8, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task: task-2\nStatus: CORTEX_STEP_STATUS_DONE", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "short_kill_after_one_ended_keeps_other_running_task",
			call: proto.Item{ID: "7@x#0", Seq: 7, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"kill","TaskId":"task-2"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "8@x#0", Seq: 8, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task killed.", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "full_status_for_ended_conv_with_short_reply_keeps_other_running_task",
			call: proto.Item{ID: "7@x#0", Seq: 7, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"status","TaskId":"` + ownConv + `/task-2"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "8@x#0", Seq: 8, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task: task-2\nStatus: CORTEX_STEP_STATUS_DONE", TS: t0.Add(time.Minute)},
			wantOpen: true,
		},
		{
			name: "full_status_for_running_conv_clears_it",
			call: proto.Item{ID: "7@x#0", Seq: 7, Role: "assistant", Kind: proto.KindToolUse, ToolName: "manage_task", ToolUseID: "m1",
				ToolInput: json.RawMessage(`{"Action":"status","TaskId":"` + otherConv + `/task-2"}`), TS: t0.Add(time.Minute)},
			res: proto.Item{ID: "8@x#0", Seq: 8, Role: "user", Kind: proto.KindToolResult, ToolUseID: "m1",
				Text: "Task: " + otherConv + "/task-2\nStatus: CORTEX_STEP_STATUS_DONE", TS: t0.Add(time.Minute)},
			wantOpen: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := buildTwoConvCase(tc.call, tc.res)
			resolved := ResolveNeutralServerRestart(context.Background(), items, false, "h1", nil, nil)
			if got := HasOpenTurn(resolved); got != tc.wantOpen {
				t.Fatalf("%s: HasOpenTurn = %v, want %v", tc.name, got, tc.wantOpen)
			}
		})
	}
}
