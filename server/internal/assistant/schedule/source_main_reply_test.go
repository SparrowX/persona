package schedule_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// sourceReportWait is how long the root waits for a source's reply before it reports (todo_source.go).
const sourceReportWait = 3 * time.Minute

func TestSourceMainReplyMatchesWakeForAHeldRun(t *testing.T) {
	items := []proto.Item{
		{Seq: 2, Kind: proto.KindToolUse, ToolUseID: "background_call"},
		{Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Still running."},
		{ID: "interim", Seq: 4, Kind: schedule.TurnDurationKind},
	}
	if reply, wait := schedule.SourceMainReplyItems(items, 4, false, sourceReportWait); len(reply) != 0 || wait != channel.HeldMost {
		t.Fatalf("the held turn must wait for background work, got %v with wait %s", reply, wait)
	}
	items = append(items,
		proto.Item{Seq: 5, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{ToolUseID: "background_call", Status: "completed"}},
		proto.Item{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Work finished."},
		proto.Item{ID: "final", Seq: 7, Kind: schedule.TurnDurationKind},
	)
	for _, heldThrough := range []int{4, -1} {
		if reply, wait := schedule.SourceMainReplyItems(items, heldThrough, false, sourceReportWait); len(reply) != 1 || reply[0].Text != "Work finished." || wait != 0 {
			t.Fatalf("the matching wake supplies the final reply with heldThrough %d, got %v with wait %s", heldThrough, reply, wait)
		}
	}
}

func TestSourceMainReplyWaitsForAllItsBackgroundWork(t *testing.T) {
	items := []proto.Item{
		{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_a"},
		{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_a", Text: "Command running in background with ID: a1."},
		{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_b"},
		{Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_b", Text: "Command running in background with ID: b1."},
		{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Both are running."},
		{ID: "first_end", Seq: 7, Kind: schedule.TurnDurationKind},
		{Seq: 8, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{ToolUseID: "call_a", Status: "completed"}},
		{Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "A passed; B is still running."},
		{ID: "a_end", Seq: 10, Kind: schedule.TurnDurationKind},
	}
	if reply, wait := schedule.SourceMainReplyItems(items, -1, false, sourceReportWait); len(reply) != 0 || wait != channel.HeldMost {
		t.Fatalf("one of two tasks reported: got %v with wait %s", reply, wait)
	}
	items = append(items,
		proto.Item{Seq: 11, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{ToolUseID: "call_b", Status: "completed"}},
		proto.Item{Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "Both passed."},
		proto.Item{ID: "b_end", Seq: 13, Kind: schedule.TurnDurationKind},
	)
	if reply, wait := schedule.SourceMainReplyItems(items, -1, false, sourceReportWait); len(reply) != 1 || reply[0].Text != "Both passed." || wait != 0 {
		t.Fatalf("both tasks reported: got %v with wait %s", reply, wait)
	}
}

// A headless main conversation (claude -p) writes no turn_duration line: its items end with the
// answer, and the node's session state or what follows says the turn is over.
func TestSourceMainReplyHeadlessTurnEnds(t *testing.T) {
	answer := []proto.Item{
		{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool_weather"},
		{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool_weather", Text: "5°C, sunny"},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Beijing is sunny."},
	}
	launch := []proto.Item{
		{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool_check"},
		{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool_check", Text: "Command running in background with ID: check1."},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Still running."},
	}
	cases := []struct {
		name  string
		items []proto.Item
		idle  bool
		reply string
		wait  time.Duration
	}{
		{"idle after its words", answer, true, "Beijing is sunny.", 0},
		{"still working", answer, false, "", sourceReportWait},
		{"idle before its words are in", answer[:2], true, "", sourceReportWait},
		{"an unrelated wake follows the answer", slices.Concat(answer, []proto.Item{
			{Seq: 5, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{TaskID: "other", Status: "completed"}},
			{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Another task finished."},
		}), false, "Beijing is sunny.", 0},
		{"another request follows the answer", slices.Concat(answer, []proto.Item{
			{Seq: 5, Role: "user", Kind: proto.KindText, Text: "Other request"},
			{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Other answer"},
		}), true, "Beijing is sunny.", 0},
		{"a message queued mid-turn does not end it", []proto.Item{
			{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Interim."},
			{Seq: 3, Role: "user", Kind: proto.KindText, Text: "Also this", Queued: true},
			{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Both done."},
		}, true, "", 0},
		{"its background work still runs", launch, true, "", channel.HeldMost},
		{"the continuation is working", slices.Concat(launch, []proto.Item{
			{Seq: 5, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{TaskID: "check1", Status: "completed"}},
			{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "The check passed."},
		}), false, "", channel.HeldMost},
		{"the continuation is idle", slices.Concat(launch, []proto.Item{
			{Seq: 5, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{TaskID: "check1", Status: "completed"}},
			{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "The check passed."},
		}), true, "The check passed.", 0},
	}
	for _, c := range cases {
		reply, wait := schedule.SourceMainReplyItems(c.items, -1, c.idle, sourceReportWait)
		var got string
		if len(reply) == 1 {
			got = reply[0].Text
		}
		if len(reply) > 1 || got != c.reply || wait != c.wait {
			t.Errorf("%s: got %v with wait %s, want %q with wait %s", c.name, reply, wait, c.reply, c.wait)
		}
	}
}
