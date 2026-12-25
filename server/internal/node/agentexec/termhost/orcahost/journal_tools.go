package orcahost

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The tools of an Orca chat in the apps' words. A call carries the name its agent gives the tool (Codex's shell,
// Antigravity's execute, Grok's run_terminal_command); the apps draw commands, files, searches and to-do lists under
// Claude Code's names and input keys (docs/integrations/runtimes.md "Content"). A tool that is the same thing goes under
// that name here, and chatTools is the whole list: any other keeps its own name and input, Claude Code's included.

// The apps' names a call can get.
const (
	toolCommand   = "Bash"
	toolRead      = "Read"
	toolWrite     = "Write"
	toolEdit      = "Edit"
	toolMultiEdit = "MultiEdit"
	toolGrep      = "Grep"
	toolGlob      = "Glob"
	toolList      = "LS"
	toolWebSearch = "WebSearch"
	toolWebFetch  = "WebFetch"
	toolTodo      = "TodoWrite"
	toolAgent     = "Agent"
)

// callInput is a call's input by key, each value as it came.
type callInput map[string]json.RawMessage

// toolReader reads a call's input as one of the apps' tools; ok is false when the input lacks what that tool's card
// is about, and the call then is not that tool.
type toolReader func(in callInput) (name string, out callInput, ok bool)

// Each key the cards read, and the providers' words for the same thing, the likelier first.
var (
	keyCommand = []string{"command", "CommandLine", "cmd"}
	keyFile    = []string{"file_path", "filePath", "target_file", "AbsolutePath", "TargetFile", "path", "Path"}
	keyContent = []string{"content", "CodeContent", "Content", "contents", "file_text"}
	keyOld     = []string{"old_string", "oldString", "old_str", "oldText", "TargetContent"}
	keyNew     = []string{"new_string", "newString", "new_str", "newText", "ReplacementContent"}
	keyPattern = []string{"pattern", "Pattern", "Query", "query", "regex", "glob_pattern"}
	keyFolder  = []string{"path", "Path", "SearchPath", "SearchDirectory", "DirectoryPath", "target_directory", "dir_path", "directory"}
	keyQuery   = []string{"query", "Query", "search_term"}
	keyURL     = []string{"url", "Url", "uri"}
	keyPrompt  = []string{"prompt", "Prompt"}
	keyAbout   = []string{"description", "Role", "TypeName"}
	keyFrom    = []string{"offset", "StartLine", "start_line"}
)

// chatTools reads each provider's tool as the apps' tool it is: the first reader whose input fits. Codex names a shell
// command after what it does (read, search, list): it is a command all the same, as in a Codex terminal's chat.
var chatTools = map[string][]toolReader{
	"shell": {readCommand}, "bash": {readCommand}, "execute": {readCommand}, "terminal": {readCommand},
	"local_shell": {readCommand}, "exec_command": {readCommand}, "shell_command": {readCommand}, "run_command": {readCommand},
	"execute_command": {readCommand}, "run_shell_command": {readCommand}, "run_terminal_command": {readCommand},
	"run_terminal_cmd": {readCommand},

	"read": {readCommand, readFile}, "read_file": {readFile}, "view_file": {readFile}, "read_text_file": {readFile},

	"write": {readWrite}, "write_file": {readWrite}, "write_to_file": {readWrite}, "create_file": {readWrite},

	"edit": {readEdit}, "edit_file": {readEdit}, "search_replace": {readEdit}, "str_replace": {readEdit}, "replace": {readEdit},
	"replace_file_content": {readEdit}, "multi_edit": {readEdit}, "multiedit": {readEdit}, "multi_replace_file_content": {readEdit},

	"grep": {readGrep}, "grep_search": {readGrep}, "search_file_content": {readGrep}, "search": {readCommand, readGrep},
	"glob": {readGlob}, "find_by_name": {readGlob}, "file_search": {readGlob},
	"list": {readCommand, readList}, "ls": {readList}, "list_dir": {readList}, "list_directory": {readList}, "list_files": {readList},

	"web_search": {readWebSearch}, "search_web": {readWebSearch}, "google_web_search": {readWebSearch}, "websearch": {readWebSearch},
	"web_fetch": {readWebFetch}, "webfetch": {readWebFetch}, "fetch": {readWebFetch}, "read_url_content": {readWebFetch},

	"todo_write": {readTodos}, "todowrite": {readTodos}, "write_todos": {readTodos}, "update_plan": {readTodos}, "update_steps": {readTodos},

	"invoke_subagent": {readSubagent}, "task": {readSubagent},
}

// chatCall is a call as the apps draw it: the tool's name and its input.
func chatCall(name string, input journalwire.CallInput, mcp *journalwire.JournalMCP) (string, callInput) {
	in := inputOf(input)
	if mcp != nil && mcp.Server != "" && mcp.Tool != "" {
		return "mcp__" + mcp.Server + "__" + mcp.Tool, in
	}
	for _, read := range chatTools[name] {
		if tool, out, ok := read(in); ok {
			return tool, out
		}
	}
	return cmp.Or(name, "tool"), in
}

// inputOf is a call's input by key, without the empty ones; an input that is no object goes under "input".
func inputOf(raw journalwire.CallInput) callInput {
	in := callInput{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || isNull(json.RawMessage(trimmed)) || !json.Valid(trimmed) {
		return in
	} else if json.Unmarshal(trimmed, &in) != nil {
		return callInput{"input": json.RawMessage(trimmed)}
	}
	maps.DeleteFunc(in, func(_ string, v json.RawMessage) bool { return isNull(v) })
	return in
}

// wire is the input as an item carries it, bounded as every tool input is; nil for none.
func (in callInput) wire() json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	return transcript.ClipToolInput(raw)
}

func isNull(v json.RawMessage) bool { return len(v) == 0 || string(v) == "null" }

func jsonText(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

// text is the first of keys that holds a text, "" for none.
func (in callInput) text(keys ...string) string {
	for _, k := range keys {
		var s string
		if v, ok := in[k]; ok && json.Unmarshal(v, &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

func (in callInput) has(keys ...string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { _, ok := in[k]; return ok })
}

// under is the input with each of keys' values under that key's first word, whichever of its words it came with.
func (in callInput) under(keys ...[]string) callInput {
	out := maps.Clone(in)
	for _, words := range keys {
		var value json.RawMessage
		for _, w := range words {
			if v, ok := in[w]; ok && value == nil {
				value = v
			}
			delete(out, w)
		}
		if value != nil {
			out[words[0]] = value
		}
	}
	return out
}

// readCommand: a shell command, without the login shell Codex wraps every one in, as a Codex terminal's chat shows it.
func readCommand(in callInput) (string, callInput, bool) {
	out := in.under(keyCommand)
	var words []string
	command := out.text("command")
	if command == "" && json.Unmarshal(out["command"], &words) == nil {
		command = strings.Join(words, " ")
	} else if command != "" {
		words = osproc.ShellWords(command)
	}
	if command == "" {
		return "", nil, false
	}
	if len(words) == 3 && slices.Contains([]string{"-c", "-lc"}, words[1]) && slices.Contains([]string{"sh", "bash", "zsh", "dash"}, path.Base(words[0])) {
		command = words[2]
	}
	out["command"] = jsonText(command)
	delete(out, "variant") // Grok's own name for the tool
	if string(out["is_background"]) == "false" {
		delete(out, "is_background")
	}
	return toolCommand, out, true
}

// file is the input of a tool about one file, its path where the cards read it.
func (in callInput) file(keys ...[]string) (callInput, bool) {
	out := in.under(append([][]string{keyFile}, keys...)...)
	delete(out, "variant")
	return out, out.text("file_path") != ""
}

func readFile(in callInput) (string, callInput, bool) {
	out, ok := in.file(keyFrom) // the line it starts at: where the apps open the file
	return toolRead, out, ok
}

func readWrite(in callInput) (string, callInput, bool) {
	out, ok := in.file(keyContent)
	return toolWrite, out, ok
}

// readEdit: one replacement in a file, or several (edits).
func readEdit(in callInput) (string, callInput, bool) {
	out, ok := in.file(keyOld, keyNew)
	if !ok || out.has("old_string", "new_string") {
		return toolEdit, out, ok
	}
	out = out.under([]string{"edits", "Edits", "ReplacementChunks"})
	var edits []callInput
	if json.Unmarshal(out["edits"], &edits) != nil || len(edits) == 0 {
		return toolEdit, out, true
	}
	for i, e := range edits {
		edits[i] = e.under(keyOld, keyNew)
	}
	out["edits"], _ = json.Marshal(edits)
	return toolMultiEdit, out, true
}

// search is the input of a tool that looks for pattern in a folder.
func (in callInput) search() (callInput, bool) {
	out := in.under(keyPattern, keyFolder)
	delete(out, "variant")
	return out, out.text("pattern") != ""
}

func readGrep(in callInput) (string, callInput, bool) {
	out, ok := in.search()
	return toolGrep, out, ok
}

func readGlob(in callInput) (string, callInput, bool) {
	out, ok := in.search()
	return toolGlob, out, ok
}

func readList(in callInput) (string, callInput, bool) {
	out := in.under(keyFolder)
	delete(out, "variant")
	return toolList, out, out.text("path") != ""
}

// readWebSearch: a search, or for Codex, whose one tool does both, the page it opened or searched in.
func readWebSearch(in callInput) (string, callInput, bool) {
	var action struct {
		Type    string   `json:"type"`
		URL     string   `json:"url"`
		Queries []string `json:"queries"`
	}
	_ = json.Unmarshal(in["action"], &action)
	if action.URL != "" && (action.Type == "openPage" || action.Type == "findInPage") {
		out := callInput{"url": jsonText(action.URL)}
		if p := in.text("pattern"); p != "" {
			out["prompt"] = jsonText(p)
		}
		return toolWebFetch, out, true
	}
	out := in.under(keyQuery)
	query := firstOf(out.text("query"), strings.Join(action.Queries, "\n"))
	if len(action.Type) > 0 { // Codex's: the action and its own words for the call repeat the query
		out = callInput{}
	}
	out["query"] = jsonText(query)
	return toolWebSearch, out, query != ""
}

func readWebFetch(in callInput) (string, callInput, bool) {
	out := in.under(keyURL)
	return toolWebFetch, out, out.text("url") != ""
}

func readSubagent(in callInput) (string, callInput, bool) {
	about := in.text(keyAbout...)
	out := in.under(keyPrompt)
	if about != "" {
		out["description"] = jsonText(about)
	}
	return toolAgent, out, out.text("prompt") != ""
}

// todo is one entry of a to-do list as the apps read it.
type todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm,omitempty"`
}

// readTodos: a to-do list, whatever the provider calls the list and its entries.
func readTodos(in callInput) (string, callInput, bool) {
	list := todosOf(in)
	if list == nil {
		return "", nil, false
	}
	raw, _ := json.Marshal(list)
	return toolTodo, callInput{"todos": raw}, true
}

// todosOf reads a to-do list's entries: Codex's plan (step), Antigravity's steps (title), the others' todos. Nil when
// there is no list, or an entry of it says nothing.
func todosOf(in callInput) []todo {
	var raw json.RawMessage
	for _, k := range []string{"todos", "plan", "steps"} {
		if v, ok := in[k]; ok {
			raw = v
			break
		}
	}
	var packed string // a list some exports write as text
	if json.Unmarshal(raw, &packed) == nil {
		raw = json.RawMessage(packed)
	}
	var entries []callInput
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil
	}
	list := make([]todo, 0, len(entries))
	for _, e := range entries {
		t := todo{Content: strings.TrimSpace(e.text("content", "step", "title", "description")), ActiveForm: e.text("activeForm")}
		if t.Content == "" {
			return nil
		}
		switch e.text("status") {
		case "completed", "done":
			t.Status = "completed"
		case "in_progress", "inProgress":
			t.Status = "in_progress"
		default: // skipped, failed and cancelled ones too: the lists the apps draw know no other state
			t.Status = "pending"
		}
		list = append(list, t)
	}
	return list
}

// todoPlan is the plan a to-do list's call left (Item.PlanSnapshot), which the apps draw as the chat's plan.
func todoPlan(in callInput) *proto.PlanSnapshot {
	var list []todo
	if json.Unmarshal(in["todos"], &list) != nil {
		return nil
	}
	plan := &proto.PlanSnapshot{Items: []proto.PlanSnapshotItem{}, Total: len(list)}
	for i, t := range list {
		switch t.Status {
		case "completed":
			plan.Done++
		case "in_progress":
			if plan.Current == "" {
				plan.Current = proto.ClipPlanLine(t.Content)
			}
		}
		if i < proto.PlanSnapshotItemsMax {
			plan.Items = append(plan.Items, proto.PlanSnapshotItem{ID: proto.PlanSnapshotItemID("todo:" + strconv.Itoa(i)),
				Subject: proto.ClipPlanSnapshotText(t.Content), Status: proto.PlanSnapshotItemStatus(t.Status)})
		}
	}
	return plan
}
