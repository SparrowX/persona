package orcahost

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// File changes. Orca keeps a change in a row of its own (journalwire.KindDiff). An agent that speaks ACP (Antigravity,
// Grok…) edits with a tool call, and the change it made follows as a row whose id names the call; Codex's edits are
// changes alone, with no call beside them. The apps draw one card per change, so a change goes on the call that made
// it, and is an edit of its own when no call shows it.

// fileChange is one file's change: what was done to it (add, update, delete, as a Codex rollout says it) and the change
// as unified diff hunks. cut: Orca left out the rest of a long one, size bytes in all.
type fileChange struct {
	path, change, diff string
	cut                bool
	size               int
}

const (
	changeAdd    = "add"
	changeUpdate = "update"
	changeDelete = "delete"

	emptyFile = "/dev/null"
	fileMark  = "diff --git "
)

// changeOf is the change a unified diff of path makes, its file headers read and dropped.
func changeOf(path string, patch *journalwire.JournalText) fileChange {
	c := fileChange{path: path, change: changeUpdate}
	if patch == nil {
		return c
	}
	c.cut, c.size = patch.Truncated, patch.ByteLength
	head, hunks := patch.Head, ""
	if i := strings.Index("\n"+patch.Head, "\n@@"); i >= 0 {
		head, hunks = patch.Head[:i], patch.Head[i:]
	}
	for _, line := range strings.Split(head, "\n") {
		switch line {
		case "--- " + emptyFile:
			c.change = changeAdd
		case "+++ " + emptyFile:
			c.change = changeDelete
		}
	}
	c.diff = strings.TrimSuffix(hunks, "\n")
	return c
}

// changesOf are the changes a file-change row holds. Codex changes several files at once: Orca joins their diffs, each
// under a "diff --git" line, in the order it names the files. Files whose parts cannot be told apart are listed without
// their lines.
func changesOf(body orcart.JournalBody) []fileChange {
	if len(body.Paths) < 2 {
		return []fileChange{changeOf(firstOf(slices.Concat(body.Paths, []string{body.Path})...), body.Patch)}
	}
	var parts []string
	if body.Patch != nil {
		head := body.Patch.Head
		if i := strings.LastIndex(head, "\n"); i >= 0 && body.Patch.Truncated && strings.HasPrefix(fileMark, head[i+1:]) {
			head = head[:i] // cut in the middle of the next file's mark
		}
		parts = strings.Split("\n"+head, "\n"+fileMark)[1:] // before the first mark: nothing
	}
	if len(parts) > len(body.Paths) {
		parts = nil
	}
	changes := make([]fileChange, len(body.Paths))
	for i, path := range body.Paths {
		changes[i] = changeOf(path, nil)
		if i < len(parts) { // fewer parts than files: Orca cut the last ones off, and maybe the end of the last one here
			cut := body.Patch.Truncated && i == len(parts)-1
			changes[i] = changeOf(path, &journalwire.JournalText{Head: parts[i], Truncated: cut})
		}
	}
	return changes
}

// codexChanges are the changes of a Codex edit that is under way, failed or was refused: there Orca keeps Codex's own
// call (apply_patch, or Diff once it only updates it) instead of a change. ok is false for any other call.
func codexChanges(body orcart.JournalBody) (changes []fileChange, ok bool) {
	in := inputOf(body.Input)
	switch body.Name {
	case "apply_patch":
		var listed []struct {
			Path string          `json:"path"`
			Diff string          `json:"diff"`
			Kind json.RawMessage `json:"kind"`
		}
		if json.Unmarshal(in["changes"], &listed) != nil {
			return nil, false
		}
		for _, l := range listed {
			if l.Path == "" {
				continue
			}
			c := fileChange{path: l.Path, change: changeUpdate, diff: l.Diff}
			var kind struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(l.Kind, &kind) != nil {
				_ = json.Unmarshal(l.Kind, &kind.Type)
			}
			if kind.Type == changeAdd || kind.Type == changeDelete {
				c.change = kind.Type
			}
			changes = append(changes, c)
		}
		return changes, len(changes) > 0
	case "Diff":
		if path := in.text("path"); path != "" {
			return []fileChange{changeOf(path, body.Output)}, true
		}
	}
	return nil, false
}

// editInput is the change as an edit's input, as the Codex reader writes it: the apps draw its diff.
func (c fileChange) editInput() callInput {
	diff := c.diff
	if c.cut {
		diff += transcript.ClipNote(max(c.size, len(diff)))
	}
	return callInput{"file_path": jsonText(c.path), "diff": jsonText(diff), "change": jsonText(c.change)}
}

// addTo puts the change on a call's outcome: its hunks, and the lines it adds and removes where all of it is here.
func (c fileChange) addTo(o *proto.ToolOutcome) {
	file := proto.OutcomeFile{Path: c.path, Created: c.change == changeAdd}
	o.Patch, o.PatchCut, file.Adds, file.Dels = transcript.PatchHunks(c.diff)
	if c.cut {
		o.PatchCut, file.Adds, file.Dels = true, 0, 0
	}
	o.Files = []proto.OutcomeFile{file}
}

// changeCall is the call that made a change, as the change's row id names it, "" when it names none (Codex's). Orca ids
// it diff:["<call id>","<path>"] at the end of the row's id, percent-encoded once for each id it is part of.
func changeCall(row orcart.JournalItem) journalwire.CallID {
	const mark = `diff:["`
	if row.Body.Kind != journalwire.KindDiff {
		return ""
	}
	id := row.ItemID
	for !strings.Contains(id, mark) {
		plain, err := url.PathUnescape(id)
		if err != nil || plain == id {
			return ""
		}
		id = plain
	}
	var names []string
	if json.NewDecoder(strings.NewReader(id[strings.LastIndex(id, mark)+len("diff:"):])).Decode(&names) != nil || len(names) == 0 {
		return ""
	}
	return journalwire.CallID(names[0])
}

// showsChange: a call's own input says what it changes, so its card shows it without the change's row.
func showsChange(tool string, in callInput) bool {
	switch tool {
	case toolEdit:
		return in.has("old_string", "new_string", "diff")
	case toolWrite:
		return in.has("content")
	case toolMultiEdit:
		return in.has("edits")
	}
	return false
}

// mayChangeFiles: a call of this tool can have a change of its own beside it. Any tool Persona does not know may.
func mayChangeFiles(tool string) bool {
	switch tool {
	case toolCommand, toolRead, toolGrep, toolGlob, toolList, toolWebSearch, toolWebFetch, toolTodo, toolAgent:
		return false
	}
	return !strings.HasPrefix(tool, "mcp__")
}

// clippedID marks a row id Orca cut for its length, and with it the call it named.
const clippedID = "~orca-oversized~"

// callChanges pairs each change in rows with the call that made it: of holds, by the call's place in rows, the changes
// its card shows, and taken the changes that need no card of their own. A command's change is never on the command,
// which has a card about something else. Where Orca cut the row's id, the edit of the same file right before the change
// is the one that made it.
func callChanges(rows []orcart.JournalItem) (of map[int][]int, taken map[int]bool) {
	of, taken = map[int][]int{}, map[int]bool{}
	calls := map[journalwire.CallID]int{}
	for i, row := range rows {
		if row.Body.Kind == journalwire.KindToolCall && row.Body.CallID != "" {
			calls[row.Body.CallID] = i
		}
		if row.Body.Kind != journalwire.KindDiff {
			continue
		}
		at, ok := calls[changeCall(row)]
		if !ok && i > 0 && strings.Contains(row.ItemID, clippedID) && rows[i-1].Body.Kind == journalwire.KindToolCall {
			tool, in := chatCall(rows[i-1].Body.Name, rows[i-1].Body.Input, rows[i-1].Body.MCP)
			at, ok = i-1, showsChange(tool, in) && in.text("file_path") == row.Body.Path
		}
		if !ok {
			continue
		}
		tool, in := chatCall(rows[at].Body.Name, rows[at].Body.Input, rows[at].Body.MCP)
		if tool == toolCommand {
			continue
		}
		file := in.text("file_path")
		same := slices.ContainsFunc(of[at], func(j int) bool { return samePatch(rows[j].Body.Patch, row.Body.Patch) })
		switch {
		case len(of[at]) == 0, file == row.Body.Path, same: // the same change under another name of the file (a link) too
			of[at], taken[i] = append(of[at], i), true
		}
	}
	return of, taken
}

// samePatch: two changes with the same hunks.
func samePatch(a, b *journalwire.JournalText) bool {
	return changeOf("", a).diff == changeOf("", b).diff
}
