package transcript

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPatchHunksReadsAnyUnifiedDiff(t *testing.T) {
	const hunks = "@@ -1,3 +1,3 @@\n a\n-b\n+c\n d"
	for name, diff := range map[string]string{
		"bare hunks":    hunks,
		"git headers":   "diff --git a/x.go b/x.go\nindex 1..2 100644\n--- a/x.go\n+++ b/x.go\n" + hunks + "\n",
		"index headers": "Index: /w/x.go\n===================================================================\n--- /w/x.go\n+++ /w/x.go\n" + hunks + "\n",
	} {
		patch, cut, adds, dels := PatchHunks(diff)
		if patch != hunks || cut || adds != 1 || dels != 1 {
			t.Errorf("%s: %q cut %v +%d -%d", name, patch, cut, adds, dels)
		}
	}
	// A removed line that reads like a file's header is a line of its hunk, a hunk's count may be left out, and the note
	// about a missing newline counts for neither side.
	patch, _, adds, dels := PatchHunks("--- a/q.sql\n+++ b/q.sql\n@@ -1 +1 @@\n--- old comment\n+-- new comment\n\\ No newline at end of file\n@@ -9,0 +10,2 @@\n+x\n+y\n")
	if want := "@@ -1,1 +1,1 @@\n--- old comment\n+-- new comment\n\\ No newline at end of file\n@@ -9,0 +10,2 @@\n+x\n+y"; patch != want || adds != 3 || dels != 1 {
		t.Errorf("patch %q +%d -%d, want %q", patch, adds, dels, want)
	}
	// Past the bound it is cut on a whole line and says so; the counts are the whole change's.
	long := "@@ -0,0 +1,2000 @@\n" + strings.Repeat("+a line of text\n", 2000)
	patch, cut, adds, dels := PatchHunks(long)
	if !cut || len(patch) > outcomePatchLen || strings.HasSuffix(patch, "\n") || adds != 2000 || dels != 0 {
		t.Errorf("long patch: %d bytes, cut %v, +%d -%d", len(patch), cut, adds, dels)
	}
	if patch, cut, adds, dels := PatchHunks("no hunks here"); patch != "" || cut || adds+dels != 0 {
		t.Errorf("no hunks: %q %v %d %d", patch, cut, adds, dels)
	}
}

func TestLightOutputNamesTheWholeSize(t *testing.T) {
	result := func(text string) proto.Item { return proto.Item{Role: "user", Kind: proto.KindToolResult, Text: text} }
	short := LightOutput(result("first lines"), 90_000)
	if short.FullSize != 90_000 || !strings.HasPrefix(short.Text, "first lines\n…（已截断") || !strings.Contains(short.Text, "90000") || Unclipped(short) != "first lines" {
		t.Errorf("a short head of a long output: %+v", short)
	}
	head := strings.Repeat("0123456789abcde\n", 1024) // 16 KiB
	long := LightOutput(result(head), 90_000)
	if long.FullSize != 90_000 || len(Unclipped(long)) > pageOutputLen || !strings.HasPrefix(head, Unclipped(long)) {
		t.Errorf("a long head: %d bytes kept, full size %d", len(long.Text), long.FullSize)
	}
	if whole := LightOutput(result("all of it"), 9); whole.FullSize != 0 || whole.Text != "all of it" {
		t.Errorf("a whole output: %+v", whole)
	}
	if light := LightOutput(result(head), len(head)); light.FullSize != len(head) {
		t.Errorf("a page's own cut: full size %d, want %d", light.FullSize, len(head))
	}
}

// A task a runtime keeps in its own record reads as a transcript's: a title of one line, the whole of it as the detail,
// and the line the hub knows in every language.
func TestTaskNoticeIsATranscriptsNotice(t *testing.T) {
	code := 2
	it := TaskNotice(proto.TaskNote{Kind: "shell", Status: "failed", ExitCode: &code, Title: "make \\\n  install"})
	if it.Role != "system" || it.Kind != proto.KindNotice || it.Text != "后台命令失败（退出码 2） · make \\" || it.Task.Title != "make \\" || it.Task.Detail != "make \\\n  install" {
		t.Errorf("a command of two lines: %+v %+v", it, it.Task)
	}
	if it := TaskNotice(proto.TaskNote{Kind: "agent", Status: "completed", Title: "Review", Detail: "Two problems."}); it.Text != "子 Agent 完成 · Review" || it.Task.Detail != "Two problems." {
		t.Errorf("a subagent: %+v %+v", it, it.Task)
	}
	if it := TaskNotice(proto.TaskNote{Kind: "task", Status: "completed", Title: "Digest"}); it.Text != "Digest" || it.Task.Detail != "" {
		t.Errorf("anything else: %+v %+v", it, it.Task)
	}
}
