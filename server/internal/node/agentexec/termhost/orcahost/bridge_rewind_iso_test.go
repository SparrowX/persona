//go:build orcaiso

package orcahost_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Rewinding an Orca chat with its files (#41573) on a real Orca, isolated (docs/operations/testing.md "Isolated Orca
// runtime (#17058)"), with a stand-in agent (orcaisotest.ChatAgent): no model, no account, no network. Three turns edit
// files in the throwaway Git repository; rewinding to the second with code_and_conversation restores the files to before
// that turn and removes the later messages. While a second chat works in the same folder, a file rewind is refused as
// rewind_busy/orca_rewind_folder_busy while a conversation-only rewind still succeeds without touching the files.
func TestOrcaIsolatedRewindFiles(t *testing.T) {
	const (
		firstID  = "4e1d0b63-2e8f-4c97-b1d5-6f3e9c8a7b20"
		secondID = "5f2e1c74-3f90-4da8-82e6-704fad9b8c31"
	)
	o := orcaisotest.Start(t)
	ctx := orcaisotest.Context(t)
	st, err := o.Client.Probe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Has(orcart.CapChatRewindFiles) {
		t.Skip("this Orca does not advertise agent-session.rewind-files.v1")
	}
	agent := o.ChatAgent(t, "grok", false)
	if err := o.Client.CreateChat(ctx, "persona-"+firstID, "", "id:"+o.Space, "grok", "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	r := runBridgeOn(t, o.Client, &bookBridgeLocal{book: orca.OpenBook("")}, 50*time.Millisecond)
	within := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); <-time.After(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %s; row=%+v, agent got %q", what, r.row(firstID), agent.Got())
			}
		}
	}
	gotCount := func(n int) {
		t.Helper()
		within("agent prompt count", func() bool { return len(agent.Got()) >= n })
	}
	writeFile := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(o.Repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readFile := func(name string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(o.Repo, name))
		if os.IsNotExist(err) {
			return "", false
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(b), true
	}
	users := func(id string) []string {
		t.Helper()
		answer, refused := r.ask(t, "session.items", map[string]any{"session_id": id, "limit": 200})
		var page struct {
			Items []proto.Item `json:"items"`
		}
		if err := json.Unmarshal([]byte(answer), &page); err != nil {
			t.Fatalf("session.items: %s %q, %v", answer, refused, err)
		}
		var out []string
		for _, it := range page.Items {
			if it.Role == "user" && it.Kind == proto.KindText && it.Text != "" {
				out = append(out, it.Text)
			}
		}
		return out
	}

	// Turn 1: create a.txt = v1.
	gotCount(1)
	writeFile("a.txt", "v1\n")
	agent.Reply(t, "Done one.")
	within("turn 1 done with rewind_code offered", func() bool {
		row := r.row(firstID)
		return row.Status == proto.StatusDone && row.Capabilities != nil && row.Capabilities.Rewind && row.Capabilities.RewindCode
	})

	// Turn 2: create b.txt = v2.
	if answer, refused := r.ask(t, "session.send", map[string]any{"session_id": firstID, "text": "two", "client_msg_id": "m-two"}); answer != `{"ok":true}` {
		t.Fatalf("send two: %s %q", answer, refused)
	}
	gotCount(2)
	writeFile("b.txt", "v2\n")
	agent.Reply(t, "Done two.")
	within("turn 2 done", func() bool { return r.row(firstID).Status == proto.StatusDone && len(users(firstID)) == 2 })

	// Turn 3: overwrite a.txt = v3.
	if answer, refused := r.ask(t, "session.send", map[string]any{"session_id": firstID, "text": "three", "client_msg_id": "m-three"}); answer != `{"ok":true}` {
		t.Fatalf("send three: %s %q", answer, refused)
	}
	gotCount(3)
	writeFile("a.txt", "v3\n")
	agent.Reply(t, "Done three.")
	within("turn 3 done", func() bool { return r.row(firstID).Status == proto.StatusDone && len(users(firstID)) == 3 })

	if a, ok := readFile("a.txt"); !ok || a != "v3\n" {
		t.Fatalf("a.txt before rewind = %q (%v)", a, ok)
	}
	if b, ok := readFile("b.txt"); !ok || b != "v2\n" {
		t.Fatalf("b.txt before rewind = %q (%v)", b, ok)
	}

	// Rewind to before "two" with code_and_conversation: a.txt goes back to v1, b.txt disappears.
	answer, refused := r.ask(t, "session.rewind", map[string]any{
		"session_id":    firstID,
		"prompt":        "two",
		"occurrence":    1,
		"prompts_after": 1,
		"restore":       "code_and_conversation",
	})
	const wantWithFiles = `{"prompt":"two","restore":"code_and_conversation","code_restored":true,"input_cleared":true}`
	if refused != "" || answer != wantWithFiles {
		t.Fatalf("rewind with files: %s %q, want %s", answer, refused, wantWithFiles)
	}
	if got := users(firstID); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("users after file rewind = %q, want [one]", got)
	}
	if a, ok := readFile("a.txt"); !ok || a != "v1\n" {
		t.Fatalf("a.txt after rewind = %q (%v), want v1", a, ok)
	}
	if b, ok := readFile("b.txt"); ok {
		t.Fatalf("b.txt still exists after rewind: %q", b)
	}

	// While another chat works in the same folder, file rewind is refused as busy, while conversation-only rewind works
	// and leaves files untouched.
	writeFile("hand.txt", "by hand\n")
	other := o.ChatAgent(t, "omp", false)
	if err := o.Client.CreateChat(ctx, "persona-"+secondID, "", "id:"+o.Space, "omp", "busy", nil, nil); err != nil {
		t.Fatal(err)
	}
	within("second chat working", func() bool { return len(other.Got()) >= 1 && r.row(secondID).Status == proto.StatusWorking })
	if answer, refused := r.ask(t, "session.rewind", map[string]any{
		"session_id":    firstID,
		"prompt":        "one",
		"occurrence":    1,
		"prompts_after": 0,
		"restore":       "code_and_conversation",
	}); refused != "rewind_busy/orca_rewind_folder_busy" {
		t.Fatalf("rewind with files while folder busy = %s %q, want rewind_busy/orca_rewind_folder_busy", answer, refused)
	}
	answer, refused = r.ask(t, "session.rewind", map[string]any{
		"session_id":    firstID,
		"prompt":        "one",
		"occurrence":    1,
		"prompts_after": 0,
		"restore":       "conversation",
	})
	if refused != "" || !strings.Contains(answer, `"code_restored":false`) || !strings.Contains(answer, `"prompt":"one"`) {
		t.Fatalf("conversation-only rewind while folder busy = %s %q", answer, refused)
	}
	if got := users(firstID); len(got) != 0 {
		t.Fatalf("users after conversation-only rewind = %q, want empty", got)
	}
	if a, ok := readFile("a.txt"); !ok || a != "v1\n" {
		t.Fatalf("a.txt after conversation-only rewind = %q (%v)", a, ok)
	}
	if h, ok := readFile("hand.txt"); !ok || h != "by hand\n" {
		t.Fatalf("hand.txt after conversation-only rewind = %q (%v)", h, ok)
	}
	other.Reply(t, "Done busy.")
	within("second chat done", func() bool { return r.row(secondID).Status == proto.StatusDone })
}
