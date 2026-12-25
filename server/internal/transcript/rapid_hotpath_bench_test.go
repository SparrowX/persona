package transcript

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func benchRapidTRItems(n int) []proto.Item {
	items := make([]proto.Item, 0, n)
	for i := 0; i < n; i++ {
		seq := i + 1
		switch i % 6 {
		case 0:
			items = append(items, proto.Item{ID: fmt.Sprintf("u%d#0", i), Seq: seq, Role: "user", Kind: proto.KindText, Text: "run the checks"})
		case 1:
			items = append(items, proto.Item{ID: fmt.Sprintf("a%d#0", i), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "running checks"})
		case 2:
			items = append(items, proto.Item{ID: fmt.Sprintf("tu%d#0", i), Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: fmt.Sprintf("t%d", i), ToolName: "Bash", ToolInput: []byte(`{"cmd":"go test"}`)})
		case 3:
			items = append(items, proto.Item{ID: fmt.Sprintf("tr%d#0", i), Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: fmt.Sprintf("t%d", i-1), Text: "ok"})
		case 4:
			items = append(items, proto.Item{ID: fmt.Sprintf("q%d#0", i), Seq: seq, Role: "user", Kind: proto.KindText, Queued: true, Text: "queued steer"})
		default:
			items = append(items, proto.Item{ID: fmt.Sprintf("d%d#0", i), Seq: seq, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: fmt.Sprintf("u%d#0", i-5)}})
		}
	}
	return items
}

// BenchmarkRapidTranscriptSettledTurnMask measures the settled-turn projection over a page.
func BenchmarkRapidTranscriptSettledTurnMask(b *testing.B) {
	items := benchRapidTRItems(240)
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		mask := SettledTurnMask(items)
		sink += len(mask)
	}
	if sink == 0 || len(items) != 240 {
		b.Fatalf("unexpected result: sink=%d items=%d", sink, len(items))
	}
}

// BenchmarkRapidTranscriptAssessTurnResume measures interrupted-reply assessment over a tool-heavy turn.
func BenchmarkRapidTranscriptAssessTurnResume(b *testing.B) {
	items := []proto.Item{{ID: "owner#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "finish the task", ClientMsgID: "owner-1"}}
	seq := 2
	for i := range 10 {
		id := fmt.Sprintf("tu-%d", i)
		items = append(items,
			proto.Item{ID: fmt.Sprintf("use%d#0", i), Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: "Bash", ToolInput: []byte(`{"cmd":"go test ./..."}`)},
			proto.Item{ID: fmt.Sprintf("res%d#0", i), Seq: seq + 1, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok"},
		)
		seq += 2
	}
	items = append(items, proto.Item{ID: "use-last#0", Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-last", ToolName: "mcp__persona__kb_search", ToolInput: []byte(`{"query":"results"}`)})
	var sink int
	var calls int
	var dangling int
	b.ReportAllocs()
	for b.Loop() {
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeEligible {
			b.Fatalf("reason = %q, want eligible", reason)
		}
		calls = boundary.ToolCalls()
		dangling = len(boundary.DanglingCalls())
		sink += calls + dangling
	}
	if sink == 0 || calls != 11 || dangling != 1 {
		b.Fatalf("unexpected result: sink=%d calls=%d dangling=%d", sink, calls, dangling)
	}
}

// BenchmarkRapidTranscriptBranchTreeReplay measures replaying a branched transcript stream
// through the branch tree (each iteration starts from an empty tree).
func BenchmarkRapidTranscriptBranchTreeReplay(b *testing.B) {
	var recs []treeRec
	prev := ""
	for i := range 40 {
		p := fmt.Sprintf("p%d", i)
		r := fmt.Sprintf("r%d", i)
		e := fmt.Sprintf("e%d", i)
		p2 := fmt.Sprintf("p2-%d", i)
		r2 := fmt.Sprintf("r2-%d", i)
		recs = append(recs,
			treeRec{seq: len(recs), uuid: p, parent: prev, prompt: true, user: true},
			treeRec{seq: len(recs), uuid: r, parent: p, reply: true},
			treeRec{seq: len(recs), uuid: e, parent: r, system: true, turnEnd: true},
			treeRec{seq: len(recs), uuid: p2, parent: prev, prompt: true, user: true},
			treeRec{seq: len(recs), uuid: r2, parent: p2, reply: true},
		)
		prev = r2
	}
	var sink int
	var hidden int
	b.ReportAllocs()
	for b.Loop() {
		var tree branchTree
		for _, rec := range recs {
			tree.add(rec)
		}
		hidden = len(tree.hidden)
		sink += hidden
	}
	if sink == 0 || hidden == 0 {
		b.Fatalf("no abandoned branch was hidden: hidden=%d", hidden)
	}
}

// BenchmarkRapidTranscriptRewindResolve measures prompt resolution for rewind over a long list.
func BenchmarkRapidTranscriptRewindResolve(b *testing.B) {
	items := make([]proto.Item, 0, 96)
	for i := range 96 {
		items = append(items, proto.Item{
			ID: fmt.Sprintf("u%d#0", i), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: fmt.Sprintf("prompt words %d", i%7),
		})
	}
	file := &File{items: items}
	target := "u48#0"
	var sink int
	var found bool
	b.ReportAllocs()
	for b.Loop() {
		prompt, occ, after, _, listed, ok := file.ResolveRewindItem(target)
		found = ok && listed && prompt != ""
		sink += occ + after
	}
	if !found || sink == 0 {
		b.Fatalf("unexpected result: found=%v sink=%d", found, sink)
	}
}
