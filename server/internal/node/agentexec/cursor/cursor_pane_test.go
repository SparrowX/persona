package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testPaneConv  = "d347d7ba-2fc0-455e-b4b4-cc1af2b96f96"
	testPaneOther = "6c2b8c00-1111-4111-8111-111111111111"
	testPaneCwd   = "/work/stargaze"
	testPaneID    = "w5:p1"
	testTurnEnded = `{"type":"turn_ended","status":"success"}`
)

func writeTestPaneChat(t *testing.T, root, cwd, native, title string, created time.Time, lines ...string) string {
	t.Helper()
	chat := filepath.Join(cursorWorkspaceDir(root, cwd), native)
	if err := os.MkdirAll(chat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{
		"schemaVersion":   1,
		"createdAtMs":     created.UnixMilli(),
		"hasConversation": true,
		"title":           title,
		"cwd":             cwd,
	})
	if err := os.WriteFile(filepath.Join(chat, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "work-stargaze", "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type testHookExtra struct {
	TranscriptPath *string `json:"transcript_path"`
	Command        string  `json:"command,omitempty"`
	Status         string  `json:"status,omitempty"`
}

func applyTestPaneHook(t *testing.T, store *PaneStore, home, pane, event, conv string, extra *testHookExtra, now time.Time) {
	t.Helper()
	in := struct {
		Conversation string `json:"conversation_id"`
		Session      string `json:"session_id"`
		Event        string `json:"hook_event_name"`
		*testHookExtra
	}{conv, conv, event, extra}
	b, _ := json.Marshal(in)
	body, ok := nodeclient.CursorReportJSON(event, b)
	if !ok {
		t.Fatalf("not a report: %s", b)
	}
	h, ok := ParseHookInput(body)
	if !ok {
		t.Fatalf("ParseHookInput refused: %s", body)
	}
	tp := SanitizeHookTranscriptPath(home, h.Conversation(), h.TranscriptPath())
	store.ApplyHook(pane, h, tp, now)
}

func resolvePaneLink(store *PaneStore, home, pane, title, cwd string) (native, path string, ok bool) {
	if r, hooked := store.Report(pane); hooked {
		p := r.path
		if p == "" {
			p = store.TranscriptOf(home, r.conversation)
		}
		return r.conversation, p, true
	}
	native = store.Guess(home, pane, title, cwd, func() (Launch, bool) {
		return store.LaunchOf(pane)
	})
	if native == "" {
		return "", "", false
	}
	return native, store.TranscriptOf(home, native), true
}

// A report from before Persona started Cursor again in the pane is an earlier Cursor's.
func TestCursorPaneIgnoresReportsFromBeforeTheLaunch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	writeTestPaneChat(t, filepath.Join(home, ".cursor"), testPaneCwd, testPaneConv, "Old", time.Now(), testCursorLine("user", "x"))
	var store PaneStore
	now := time.Now()
	applyTestPaneHook(t, &store, home, testPaneID, "sessionStart", testPaneConv, nil, now)
	store.NoteLaunch(testPaneID, testPaneCwd, now.Add(time.Second))
	if native, _, ok := resolvePaneLink(&store, home, testPaneID, "Something else", testPaneCwd); ok {
		t.Fatalf("linked to the earlier Cursor's conversation %q", native)
	}
}

// Without hooks, a pane Persona started is linked only when exactly one conversation was created in its working
// directory after the start with the pane's title.
func TestCursorPaneGuessMustBeUnique(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	launched := time.Now().Add(-time.Minute)
	var store PaneStore
	store.NoteLaunch(testPaneID, testPaneCwd, launched)

	// One from before the start with the same title, one after with another title: neither fits.
	writeTestPaneChat(t, root, testPaneCwd, testPaneOther, "Go Superagent Review", launched.Add(-time.Hour), testCursorLine("user", "old"))
	path := writeTestPaneChat(t, root, testPaneCwd, testPaneConv, "Project Review Assistant", launched.Add(time.Second), testCursorLine("user", "new"))
	if native, _, ok := resolvePaneLink(&store, home, testPaneID, "Go Superagent Review", testPaneCwd); ok {
		t.Fatalf("guessed %q though no conversation fits", native)
	}

	// The pane's title now matches the new one: linked.
	store.ClearGuess(testPaneID)
	if native, got, ok := resolvePaneLink(&store, home, testPaneID, "Project Review Assistant", testPaneCwd); !ok || native != testPaneConv || got != path {
		t.Fatalf("guess = %q %q %v", native, got, ok)
	}

	// A second fitting conversation makes it ambiguous: none.
	const third = "77777777-7777-4777-8777-777777777777"
	writeTestPaneChat(t, root, testPaneCwd, third, "Project Review Assistant", launched.Add(2*time.Second), testCursorLine("user", "twin"))
	store.ClearGuess(testPaneID)
	if native, _, ok := resolvePaneLink(&store, home, testPaneID, "Project Review Assistant", testPaneCwd); ok {
		t.Fatalf("guessed %q among two candidates", native)
	}

	// A Cursor the person started (no start recorded) is never guessed.
	if native, _, ok := resolvePaneLink(&store, home, "w9:p1", "Project Review Assistant", testPaneCwd); ok {
		t.Fatalf("guessed %q for a pane Persona did not start", native)
	}
}

// The status follows the reported turn: working from the prompt to its end even when the screen reads idle, idle
// after a stop or once the transcript ends the turn, and a blocked screen with no turn running is old words on it.
func TestCursorPaneStatusFollowsTheTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	path := writeTestPaneChat(t, filepath.Join(home, ".cursor"), testPaneCwd, testPaneConv, "T", time.Now(),
		testCursorLine("user", "<user_query>\nq\n</user_query>"))
	var store PaneStore
	statusOf := func(base string, now time.Time) string {
		r, hooked := store.Report(testPaneID)
		return ResolvePaneStatus(base, r, hooked, now, func(native string) string {
			return store.TranscriptOf(home, native)
		}, store.TranscriptEnded, func() string {
			if _, p, ok := resolvePaneLink(&store, home, testPaneID, "T", testPaneCwd); ok {
				return p
			}
			return ""
		})
	}

	if got := statusOf(proto.StatusIdle, time.Now()); got != proto.StatusIdle {
		t.Fatalf("no hooks, an unlinked pane: %s", got)
	}
	applyTestPaneHook(t, &store, home, testPaneID, "sessionStart", testPaneConv, nil, time.Now())
	if got := statusOf(proto.StatusBlocked, time.Now()); got != proto.StatusIdle {
		t.Fatalf("blocked with no turn running: %s", got)
	}
	applyTestPaneHook(t, &store, home, testPaneID, "beforeSubmitPrompt", testPaneConv, nil, time.Now())
	if got := statusOf(proto.StatusIdle, time.Now()); got != proto.StatusWorking {
		t.Fatalf("a turn runs: %s", got)
	}
	if got := statusOf(proto.StatusBlocked, time.Now()); got != proto.StatusBlocked {
		t.Fatalf("an approval within the turn: %s", got)
	}
	// The transcript ends the turn (an aborted turn has no stop): idle.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(testTurnEnded + "\n")
	_ = f.Close()
	later := time.Now().Add(time.Second)
	_ = os.Chtimes(path, later, later)
	if got := statusOf(proto.StatusIdle, time.Now()); got != proto.StatusIdle {
		t.Fatalf("after turn_ended: %s", got)
	}
	applyTestPaneHook(t, &store, home, testPaneID, "beforeSubmitPrompt", testPaneConv, nil, time.Now())
	applyTestPaneHook(t, &store, home, testPaneID, "stop", testPaneConv, &testHookExtra{Status: "completed"}, time.Now())
	if got := statusOf(proto.StatusIdle, time.Now()); got != proto.StatusIdle {
		t.Fatalf("after stop: %s", got)
	}
}

// Without hooks, a linked transcript written a moment ago that has not ended its turn reads as working.
func TestCursorPaneStatusFromTheTranscriptAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	var store PaneStore
	store.NoteLaunch(testPaneID, testPaneCwd, time.Now().Add(-time.Minute))
	path := writeTestPaneChat(t, filepath.Join(home, ".cursor"), testPaneCwd, testPaneConv, "T", time.Now(),
		testCursorLine("user", "<user_query>\nq\n</user_query>"))
	statusOf := func(now time.Time) string {
		r, hooked := store.Report(testPaneID)
		return ResolvePaneStatus(proto.StatusIdle, r, hooked, now, func(native string) string {
			return store.TranscriptOf(home, native)
		}, store.TranscriptEnded, func() string {
			if _, p, ok := resolvePaneLink(&store, home, testPaneID, "T", testPaneCwd); ok {
				return p
			}
			return ""
		})
	}

	if got := statusOf(time.Now()); got != proto.StatusWorking {
		t.Fatalf("fresh unfinished transcript: %s", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(testTurnEnded + "\n")
	_ = f.Close()
	if got := statusOf(time.Now()); got != proto.StatusIdle {
		t.Fatalf("ended transcript: %s", got)
	}
}

// Reports with a transcript outside Cursor's directory keep the link and command, but drop the foreign path.
func TestCursorHookSanitizeForeignPathsAndCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	var store PaneStore
	now := time.Now()
	foreign := "/etc/" + testPaneConv + ".jsonl"
	applyTestPaneHook(t, &store, home, testPaneID, "beforeShellExecution", testPaneConv, &testHookExtra{
		TranscriptPath: &foreign,
		Command:        "git status",
	}, now)
	r, ok := store.Report(testPaneID)
	if !ok || r.Path() != "" || r.command != "git status" {
		t.Fatalf("report = %+v", r)
	}
	if got := store.PaneCommand(testPaneID, now); got != "git status" {
		t.Fatalf("command = %q", got)
	}
	if _, ok := ParseHookInput(json.RawMessage(`{"event":"stop","conversation":"x"}`)); ok {
		t.Fatal("accepted a report without a valid conversation id")
	}

	// Valid path under Cursor home with matching <conv>.jsonl suffix is preserved; wrong suffix or relative path is dropped.
	validPath := filepath.Join(home, ".cursor", "projects", "work", "agent-transcripts", testPaneConv, testPaneConv+".jsonl")
	if got := SanitizeHookTranscriptPath(home, testPaneConv, validPath); got != validPath {
		t.Fatalf("valid path = %q, want %q", got, validPath)
	}
	if got := SanitizeHookTranscriptPath(home, testPaneConv, filepath.Join(home, ".cursor", "other.jsonl")); got != "" {
		t.Fatalf("mismatched suffix accepted: %q", got)
	}
	if got := SanitizeHookTranscriptPath(home, testPaneConv, testPaneConv+".jsonl"); got != "" {
		t.Fatalf("relative path accepted: %q", got)
	}
}

func TestNormalizeDefaultModeAndHasACPDiskSession(t *testing.T) {
	if got := NormalizeDefaultMode(""); got != proto.ModeBypass {
		t.Fatalf("empty mode = %q, want %q", got, proto.ModeBypass)
	}
	if got := NormalizeDefaultMode("accept-edits"); got != "acceptEdits" {
		t.Fatalf("accept-edits = %q, want acceptEdits", got)
	}
	if got := NormalizeDefaultMode("bogus"); got != proto.ModeBypass {
		t.Fatalf("unsupported mode = %q, want %q", got, proto.ModeBypass)
	}

	home := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	if HasACPDiskSession(home, "not-a-cursor-id") {
		t.Fatal("expected non-cursor id to return false")
	}
	if HasACPDiskSession(home, IDPrefix+testPaneConv) {
		t.Fatal("expected missing disk session to return false")
	}
	dir := filepath.Join(cursorACPSessionsRoot(home), testPaneConv)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(cursorACPMeta{SchemaVersion: 1, Cwd: testPaneCwd, Title: "disk"})
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "store.db"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasACPDiskSession(home, IDPrefix+testPaneConv) {
		t.Fatal("expected valid ACP disk session to return true")
	}
}
