package orcahost

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The rows of an Orca chat as Orca 1.4.322 writes them (the shapes of live chats, the words invented).

type body = orcarttest.Params

func said(role, text string) body {
	return body{"kind": "message", "role": role, "blocks": []any{body{"type": "text", "text": text}}}
}

func called(id, name, input, state string, more ...body) body {
	b := body{"kind": "tool-call", "callId": id, "name": name, "input": json.RawMessage(input), "state": state}
	for _, m := range more {
		for k, v := range m {
			b[k] = v
		}
	}
	return b
}

func ended(output string, code int) body { return body{"output": output, "exitCode": code} }

func changed(path, patch string) body { return body{"kind": "diff", "path": path, "patch": patch} }

// changeID is the id of the row an ACP agent's change is in: the call and the file, inside the ids Orca wraps it in.
func changeID(call, path string) string {
	names, _ := json.Marshal([]string{call, path})
	return "legacy:antigravity:s1:" + url.PathEscape("item:p:"+url.PathEscape("turn-1/diff:"+string(names)))
}

const (
	hunk    = "@@ -1,2 +1,2 @@\n package app\n-var Port = 80\n+var Port = 8080"
	acpDiff = "Index: /w/app/main.go\n===================================================================\n" +
		"--- /w/app/main.go\n+++ /w/app/main.go\n" + hunk + "\n"
)

// rowsOf are all the rows of a journal as a page gives them.
func rowsOf(t *testing.T, j *orcarttest.Journal) []orcart.JournalItem {
	t.Helper()
	raw, err := json.Marshal(j.History(body{"direction": "tail", "limit": float64(1 << 20)})["page"])
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []orcart.JournalItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func chatOf(t *testing.T, bodies ...body) []proto.Item {
	t.Helper()
	j := orcarttest.NewJournal("ep-1")
	for i, b := range bodies {
		j.Write(fmt.Sprintf("row-%d", i+1), b)
	}
	return chatItems(rowsOf(t, j), itemOptions{})
}

func sameJSON(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: %v", want, err)
	}
	return json.Unmarshal(got, &g) == nil && reflect.DeepEqual(g, w)
}

// Each provider names its tools its own way; the apps draw the ones that are the same thing under one name and one set
// of input keys. A name nobody knows stays, with its input.
func TestChatToolsAreTheAppsTools(t *testing.T) {
	for _, c := range []struct{ name, input, tool, want string }{
		// Codex: every command goes through the login shell, whatever Orca calls it after what it does.
		{"shell", `{"command":"/usr/bin/zsh -lc \"go test ./...\"","cwd":"/w/app"}`, "Bash", `{"command":"go test ./...","cwd":"/w/app"}`},
		{"read", `{"command":"bash -lc 'sed -n 1,40p main.go'","cwd":"/w/app"}`, "Bash", `{"command":"sed -n 1,40p main.go","cwd":"/w/app"}`},
		{"search", `{"command":["rg","-n","Port"]}`, "Bash", `{"command":"rg -n Port"}`},
		{"web_search", `{"action":{"type":"search","queries":["go release notes"]},"query":"go release notes","description":"Search"}`, "WebSearch", `{"query":"go release notes"}`},
		{"web_search", `{"action":{"type":"openPage","url":"https://go.dev/doc"},"url":"https://go.dev/doc"}`, "WebFetch", `{"url":"https://go.dev/doc"}`},
		{"web_search", `{"action":{"type":"findInPage","url":"https://go.dev/doc","pattern":"generics"},"pattern":"generics"}`, "WebFetch", `{"url":"https://go.dev/doc","prompt":"generics"}`},
		// Antigravity.
		{"execute", `{"command":"npm test"}`, "Bash", `{"command":"npm test"}`},
		{"read_file", `{"file_path":"/w/app/main.go","StartLine":10,"EndLine":20}`, "Read", `{"file_path":"/w/app/main.go","offset":10,"EndLine":20}`},
		{"write_file", `{"file_path":"/w/app/a.txt","content":"one","Overwrite":true}`, "Write", `{"file_path":"/w/app/a.txt","content":"one","Overwrite":true}`},
		{"edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, "Edit", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`},
		{"edit_file", `{"file_path":"/w/app/main.go","edits":[{"old_string":"a","new_string":"b"},{"oldText":"c","newText":"d"}]}`, "MultiEdit",
			`{"file_path":"/w/app/main.go","edits":[{"old_string":"a","new_string":"b"},{"old_string":"c","new_string":"d"}]}`},
		{"search_web", `{"query":"weather","domain":""}`, "WebSearch", `{"query":"weather","domain":""}`},
		{"update_steps", `{"steps":[{"title":"Read","status":"done"},{"title":"Fix","status":"in_progress"},{"title":"Test","status":"pending"}]}`, "TodoWrite",
			`{"todos":[{"content":"Read","status":"completed"},{"content":"Fix","status":"in_progress"},{"content":"Test","status":"pending"}]}`},
		{"invoke_subagent", `{"Prompt":"Look at the docs","Role":"Reader","TypeName":"research"}`, "Agent",
			`{"prompt":"Look at the docs","description":"Reader","Role":"Reader","TypeName":"research"}`},
		{"generate_image", `{"Prompt":"a cat"}`, "generate_image", `{"Prompt":"a cat"}`},
		// Grok.
		{"run_terminal_command", `{"command":"ls","description":"List","is_background":false,"variant":"Bash"}`, "Bash", `{"command":"ls","description":"List"}`},
		{"read_file", `{"target_file":"main.go","offset":5,"variant":"Read"}`, "Read", `{"file_path":"main.go","offset":5}`},
		{"search_replace", `{"file_path":"main.go","old_string":"a","new_string":"b"}`, "Edit", `{"file_path":"main.go","old_string":"a","new_string":"b"}`},
		{"grep", `{"pattern":"Port","path":"/w/app","glob":"*.go"}`, "Grep", `{"pattern":"Port","path":"/w/app","glob":"*.go"}`},
		{"list_dir", `{"target_directory":"/w/app"}`, "LS", `{"path":"/w/app"}`},
		// Claude Code's own names, and one of a tool Orca has not seen either.
		{"Bash", `{"command":"ls"}`, "Bash", `{"command":"ls"}`},
		{"read_file", `{"handle":7}`, "read_file", `{"handle":7}`},
		{"", `"free text"`, "tool", `{"input":"free text"}`},
	} {
		items := chatOf(t, called("c1", c.name, c.input, "running"))
		if len(items) != 1 || items[0].Kind != proto.KindToolUse || items[0].Role != "assistant" || items[0].ToolUseID != "c1" ||
			items[0].ToolName != c.tool || !sameJSON(t, items[0].ToolInput, c.want) {
			t.Errorf("%s %s:\n got %s %s\nwant %s %s", c.name, c.input, items[0].ToolName, items[0].ToolInput, c.tool, c.want)
		}
	}
	mcp := chatOf(t, called("c1", "docs/search_pages", `{"q":"x"}`, "running", body{"mcpIdentity": body{"server": "docs", "tool": "search_pages"}}))
	if mcp[0].ToolName != "mcp__docs__search_pages" {
		t.Errorf("an MCP call is %q", mcp[0].ToolName)
	}
}

// What a call gave is a result of its own: how it went, its exit code, how long it took and what it printed, a cut
// output saying so with its whole size. A running call has none.
func TestChatToolResults(t *testing.T) {
	long := strings.Repeat("0123456789abcde\n", 2000) // 32,000 bytes: Orca gives the first 16 KiB
	items := chatOf(t,
		called("run", "shell", `{"command":"sleep 9"}`, "running"),
		called("ok", "shell", `{"command":"go vet"}`, "completed", ended("clean", 0), body{"durationMs": 1500.4}),
		called("bad", "execute", `{"command":"npm test"}`, "completed", ended("1 failed", 1)),
		called("no", "edit_file", `{"file_path":"a","old_string":"x","new_string":"y"}`, "failed", body{"output": "no such text"}),
		called("cut-off", "shell", `{"command":"make"}`, "failed", body{"endedAs": "interrupted"}),
		called("long", "shell", `{"command":"cat big"}`, "completed", ended(long, 0)),
		called("web", "web_search", `{"action":{"type":"search"},"query":"go"}`, "completed",
			body{"webSearchResults": []any{body{"title": "Go", "url": "https://go.dev"}, body{"url": "https://pkg.go.dev"}}}),
		called("edit", "edit_file", `{"file_path":"a","old_string":"x","new_string":"y"}`, "completed", body{"output": "{}"}),
		called("list", "update_steps", `{"steps":[{"title":"Read","status":"done"},{"title":"Fix","status":"in_progress"}]}`, "completed"))
	results := map[string]proto.Item{}
	calls := 0
	for _, it := range items {
		switch it.Kind {
		case proto.KindToolUse:
			calls++
		case proto.KindToolResult:
			if _, twice := results[it.ToolUseID]; twice || it.Role != "user" || it.Outcome == nil {
				t.Errorf("result %+v", it)
			}
			results[it.ToolUseID] = it
		}
	}
	if _, has := results["run"]; has || calls != 9 || len(results) != 8 {
		t.Fatalf("%d calls, %d results, the running one's %v", calls, len(results), has)
	}
	check := func(id string, isError bool, status, text string) proto.Item {
		t.Helper()
		it := results[id]
		if it.IsError != isError || it.Outcome.Status != status || it.Text != text {
			t.Errorf("%s: error %v, %s, %q; want %v, %s, %q", id, it.IsError, it.Outcome.Status, it.Text, isError, status, text)
		}
		return it
	}
	ok := check("ok", false, proto.OutcomeOK, "clean")
	if ok.Outcome.ExitCode == nil || *ok.Outcome.ExitCode != 0 || ok.Outcome.DurationMS == nil || *ok.Outcome.DurationMS != 1500 {
		t.Errorf("a clean command's outcome %+v", ok.Outcome)
	}
	if bad := check("bad", true, proto.OutcomeFailed, "1 failed\n(exit code 1)"); *bad.Outcome.ExitCode != 1 {
		t.Errorf("exit code %d", *bad.Outcome.ExitCode)
	}
	check("no", true, proto.OutcomeFailed, "no such text")
	check("cut-off", true, proto.OutcomeInterrupted, "")
	check("web", false, proto.OutcomeOK, "Go  https://go.dev\nhttps://pkg.go.dev")
	check("edit", false, proto.OutcomeOK, "")
	if plan := check("list", false, proto.OutcomeOK, "").PlanSnapshot; plan == nil || plan.Total != 2 || plan.Done != 1 || plan.Current != "Fix" {
		t.Errorf("plan %+v", plan)
	}
	cut := results["long"]
	if cut.FullSize != len(long) || !strings.HasSuffix(cut.Text, "（已截断，点开看全文，共 32000 字节）") || transcript.Unclipped(cut) != long[:len(transcript.Unclipped(cut))] {
		t.Errorf("a cut output: %d bytes in all, ends %q", cut.FullSize, cut.Text[len(cut.Text)-60:])
	}
}

// A change goes on the call that made it, once, however Orca files it: named by its row's id, or right after its edit
// when that id was cut. One nobody else shows (Codex's) is an edit of its own.
func TestChatChangesShowOnce(t *testing.T) {
	const file = "/w/app/main.go"
	edit := called("c1", "edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, "completed", body{"output": "{}"})
	one := func(t *testing.T, write func(j *orcarttest.Journal)) (call, result proto.Item) {
		t.Helper()
		j := orcarttest.NewJournal("ep-1")
		write(j)
		items := chatItems(rowsOf(t, j), itemOptions{})
		if len(items) != 2 || items[0].Kind != proto.KindToolUse || items[1].Kind != proto.KindToolResult ||
			items[0].ToolUseID == "" || items[0].ToolUseID != items[1].ToolUseID || items[1].Outcome == nil {
			t.Fatalf("not one call and its result: %+v", items)
		}
		return items[0], items[1]
	}
	patched := func(t *testing.T, result proto.Item) {
		t.Helper()
		if o := result.Outcome; o.Patch != hunk || o.PatchCut || len(o.Files) != 1 || o.Files[0] != (proto.OutcomeFile{Path: file, Adds: 1, Dels: 1}) {
			t.Errorf("outcome %+v", result.Outcome)
		}
	}
	t.Run("named by the change's id", func(t *testing.T) {
		call, result := one(t, func(j *orcarttest.Journal) {
			j.Write("tool:c1", edit)
			j.Write(changeID("c1", file), changed(file, acpDiff))
		})
		if call.ToolName != "Edit" || !sameJSON(t, call.ToolInput, `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`) {
			t.Errorf("call %s %s", call.ToolName, call.ToolInput)
		}
		patched(t, result)
	})
	t.Run("filed twice, under a link too", func(t *testing.T) {
		_, result := one(t, func(j *orcarttest.Journal) {
			j.Write("tool:c1", edit)
			j.Write(changeID("c1", file), changed(file, acpDiff))
			j.Write(changeID("c1", "/link/main.go"), changed("/link/main.go", strings.ReplaceAll(acpDiff, "/w/app", "/link")))
		})
		patched(t, result)
	})
	t.Run("an id Orca cut", func(t *testing.T) {
		_, result := one(t, func(j *orcarttest.Journal) {
			j.Write("tool:c1", edit)
			j.Write("legacy:antigravity:s1:item%3Ap~orca-oversized~2048~0123456789abcdef", changed(file, acpDiff))
		})
		patched(t, result)
	})
	t.Run("a tool that does not say what it changed", func(t *testing.T) {
		call, result := one(t, func(j *orcarttest.Journal) {
			j.Write("tool:c1", called("c1", "apply_edits", `{"id":4}`, "completed"))
			j.Write(changeID("c1", file), changed(file, acpDiff))
		})
		if want, _ := json.Marshal(body{"file_path": file, "diff": hunk, "change": "update"}); call.ToolName != "Edit" || !sameJSON(t, call.ToolInput, string(want)) {
			t.Errorf("call %s %s", call.ToolName, call.ToolInput)
		}
		patched(t, result)
	})
	t.Run("Codex's one file", func(t *testing.T) {
		call, result := one(t, func(j *orcarttest.Journal) { j.Write("item-7", changed(file, hunk+"\n")) })
		if want, _ := json.Marshal(body{"file_path": file, "diff": hunk, "change": "update"}); call.ToolName != "Edit" || !sameJSON(t, call.ToolInput, string(want)) {
			t.Errorf("call %s %s", call.ToolName, call.ToolInput)
		}
		if result.Text != "update "+file || result.IsError {
			t.Errorf("result %+v", result)
		}
		patched(t, result)
	})
	t.Run("a command's change is an edit beside it", func(t *testing.T) {
		j := orcarttest.NewJournal("ep-1")
		j.Write("tool:c1", called("c1", "execute", `{"command":"sed -i s/80/8080/ main.go"}`, "completed", ended("", 0)))
		j.Write(changeID("c1", file), changed(file, acpDiff))
		items := chatItems(rowsOf(t, j), itemOptions{})
		if len(items) != 4 || items[0].ToolName != "Bash" || items[1].Outcome.Patch != "" || items[2].ToolName != "Edit" || items[3].Outcome.Patch != hunk {
			t.Fatalf("items %+v", items)
		}
	})
	t.Run("Codex's several files", func(t *testing.T) {
		b := changed("3 files", "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n"+hunk+
			"\ndiff --git a/new.go b/new.go\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1 @@\n+package app"+
			"\ndiff --git a/old.go b/old.go\n--- a/old.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-package app\n")
		b["paths"] = []any{"main.go", "new.go", "old.go"}
		var got []string
		for _, it := range chatOf(t, b) {
			if it.Kind == proto.KindToolResult {
				f := it.Outcome.Files[0]
				got = append(got, fmt.Sprintf("%s +%d -%d %v", it.Text, f.Adds, f.Dels, f.Created))
			}
		}
		if want := []string{"update main.go +1 -1 false", "add new.go +1 -0 true", "delete old.go +0 -1 false"}; !reflect.DeepEqual(got, want) {
			t.Errorf("changes %q, want %q", got, want)
		}
		// Cut by Orca in the middle of the next file's mark: the mark's start is no line of the file before.
		whole := b["patch"].(string)
		head := whole[:strings.Index(whole, "\ndiff --git a/new.go")+len("\ndiff --g")]
		cut := changesOf(orcart.JournalBody{Kind: "diff", Paths: []string{"main.go", "new.go", "old.go"}, Patch: &journalwire.JournalText{Head: head, ByteLength: len(whole), Truncated: true}})
		if len(cut) != 3 || cut[0].diff != hunk || !cut[0].cut || cut[1].diff != "" || cut[2].path != "old.go" {
			t.Errorf("cut in a mark %+v", cut)
		}
	})
	t.Run("Codex's edit under way, then refused", func(t *testing.T) {
		const input = `{"changes":[{"path":"main.go","diff":"@@ -1 +1 @@\n-a\n+b","kind":{"type":"update"}}]}`
		running := chatOf(t, called("c1", "apply_patch", input, "running"))
		if len(running) != 1 || running[0].ToolName != "Edit" || running[0].ID != "1#0" {
			t.Fatalf("under way %+v", running)
		}
		failed := chatOf(t, called("c1", "apply_patch", input, "failed", body{"output": "Patch does not apply"}))
		if len(failed) != 2 || failed[0].ID != "1#0" || !failed[1].IsError || failed[1].Text != "Patch does not apply" || failed[1].Outcome.Status != proto.OutcomeFailed {
			t.Fatalf("refused %+v", failed)
		}
		// Of two files, each keeps the number of its result for when that comes.
		two := chatOf(t, called("c2", "apply_patch", `{"changes":[{"path":"a.go","diff":"@@ -1 +1 @@\n-a\n+b"},{"path":"b.go","diff":"@@ -1 +1 @@\n-a\n+b"}]}`, "running"))
		if len(two) != 2 || two[0].ID != "1#0" || two[1].ID != "1#2" || two[0].ToolUseID == two[1].ToolUseID {
			t.Fatalf("two files under way %+v", two)
		}
	})
}

// A subagent's own rows are not the chat's: a chat with a busy subagent shows its own conversation.
func TestChatLeavesOutASubagentsRows(t *testing.T) {
	j := orcarttest.NewJournal("ep-1")
	j.Write("u", said("user", "Look around"))
	j.WriteAs("agent-1", "x1", said("assistant", "I am the subagent"))
	j.WriteAs("agent-1", "x2", called("c9", "shell", `{"command":"ls"}`, "completed"))
	j.Write("a", said("assistant", "Done."))
	items := chatItems(rowsOf(t, j), itemOptions{})
	if len(items) != 2 || items[0].Text != "Look around" || items[1].Text != "Done." || items[1].ID != "4#0" {
		t.Fatalf("items %+v", items)
	}
}

// The older form, tool calls as blocks of a reply (chats imported from a transcript), still reads: a result without a
// call id answers the oldest call not answered yet.
func TestChatToolBlocksOfAReply(t *testing.T) {
	items := chatOf(t,
		body{"kind": "message", "role": "assistant", "blocks": []any{
			body{"type": "text", "text": "Two things."},
			body{"type": "tool-call", "name": "Bash", "input": body{"command": "go test ./..."}},
			body{"type": "tool-call", "callId": "c2", "name": "shell", "input": body{"command": "go vet ./..."}},
			// Codex's question it does not wait for: the text beside it says it all.
			body{"type": "tool-call", "name": "request_user_input_async", "input": body{"questions": []any{}}}}},
		body{"kind": "message", "role": "user", "blocks": []any{
			body{"type": "tool-result", "callId": "c2", "output": "clean"}, body{"type": "tool-result", "output": "1 failed", "isError": true}}})
	var got []string
	for _, it := range items {
		got = append(got, strings.Join([]string{it.ID, it.Role, it.Kind, it.ToolName, it.ToolUseID, it.Text, fmt.Sprint(it.IsError)}, "|"))
	}
	want := []string{"1#0|assistant|text|||Two things.|false", "1#1|assistant|tool_use|Bash|row-1#1||false", "1#2|assistant|tool_use|Bash|c2||false",
		"2#0|user|tool_result||c2|clean|false", "2#1|user|tool_result||row-1#1|1 failed|true"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("items\n %s\nwant\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}
}
