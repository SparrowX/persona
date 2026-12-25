// Package tuisubmittest holds the fixtures that check, through the node, which queued messages an interactive Claude
// Code conversation recovers.
//
//persona:layer testkit
package tuisubmittest

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
)

// CheckSenders sends one message per case to a conversation with a supervision role and checks whether the node tracks
// it for recovery. send starts the conversation (as a task's session when task), sends the message through method with
// params over its own, and returns the delivery ID the message was tracked under.
func CheckSenders(t *testing.T, send func(t *testing.T, method, role string, task bool, params map[string]any) string) {
	t.Helper()
	source := func(kind string) map[string]any {
		return map[string]any{"message_source": map[string]any{"kind": kind}}
	}
	for _, tc := range []struct {
		name, method, role string
		task               bool
		params             map[string]any
		want               bool
	}{
		{name: "owner in main", role: "main", want: true},
		{name: "owner in a direction", role: "leader", want: true},
		{name: "owner in a side chat", role: "side", want: true},
		{name: "supervision", role: "leader", params: source(proto.SourceSupervision)},
		{name: "schedule", role: "main", params: source(proto.SourceScheduledTask)},
		{name: "another conversation", role: "main", params: source(proto.SourceConversation)},
		{name: "notice", role: "main", params: source(proto.SourceNotice)},
		{name: "unmarked by the hub", role: "main", params: map[string]any{"recover_owner_input": false}},
		{name: "manager once", role: "main", params: map[string]any{"once_id": "once"}},
		{name: "assistant.send", method: "assistant.send", role: "main"},
		{name: "background", role: "background"},
		{name: "task", role: "leader", task: true},
		{name: "scheduled run", role: "side", params: map[string]any{"origin": "task", "origin_known": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"text": "queued words", "client_msg_id": "owner-" + tc.name, "claude_interactive": true,
				"recover_owner_input": true, "supervision_role": tc.role}
			maps.Copy(params, tc.params)
			want := ""
			if tc.want {
				want = "owner-" + tc.name
			}
			if got := send(t, cmp.Or(tc.method, "session.send"), tc.role, tc.task, params); got != want {
				t.Fatalf("tracked under %q, want %q", got, want)
			}
		})
	}
}

// CheckReplacement queues supervision messages before and between two of the owner's, replaces the process before it
// reads any, and checks that the next one types only the owner's, in order and before a new message. track returns the
// delivery ID the node gives a message; submit runs a bridge's submit loop over the lines until ctx ends.
func CheckReplacement(t *testing.T, track func(ctx context.Context, owner, text string) string,
	submit func(ctx context.Context, path string, j *tuisubmit.InputJournal, pane tuisubmit.InputPane, replay [][]byte, lines <-chan []byte, typeText func(string) error)) {
	t.Helper()
	dir := t.TempDir()
	path, journal := filepath.Join(dir, "session.jsonl"), filepath.Join(dir, "pending.json")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows := json.NewEncoder(f)
	run := func(j *tuisubmit.InputJournal, pane int, replay [][]byte, typeText func(string) error, messages ...[2]string) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		lines := make(chan []byte, len(messages))
		for i, m := range messages {
			line, err := json.Marshal(map[string]any{"type": "user", "uuid": m[1], "client_msg_id": track(ctx, m[0], m[1]),
				"sent_at": time.Now().Add(time.Duration(i)), "message": map[string]string{"content": m[1]}})
			if err != nil {
				t.Fatal(err)
			}
			lines <- line
		}
		last := messages[len(messages)-1][1]
		submit(ctx, path, j, tuisubmit.CaptureInputPane(pane), replay, lines, func(text string) error {
			if strings.HasPrefix(text, last) {
				cancel()
			}
			return typeText(text)
		})
	}
	open := func() *tuisubmit.InputJournal {
		j, err := tuisubmit.OpenInputJournal(journal)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	first := open()
	run(first, 2_147_483_646, nil, func(text string) error {
		return rows.Encode(map[string]string{"type": "queue-operation", "operation": "enqueue", "content": text})
	}, [2]string{"", "report before"}, [2]string{"first", "first queued"}, [2]string{"", "report between"}, [2]string{"second", "second queued"})
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next := open()
	defer next.Close()
	replay, outcomes, err := next.Recover(t.Context())
	if err != nil || len(outcomes) != 0 {
		t.Fatalf("recover: outcomes %v, error %v", outcomes, err)
	}
	var typed []string
	run(next, 43, replay, func(text string) error {
		words, _, _ := strings.Cut(text, "\n\n<persona-context>\nPersona delivery reference:")
		typed = append(typed, words)
		return nil
	}, [2]string{"next", "next owner input"})
	if want := []string{"first queued", "second queued", "next owner input"}; !slices.Equal(typed, want) {
		t.Fatalf("typed after replacing the process = %q, want %q", typed, want)
	}
}

// CheckLookedAt leaves a waiting input in the journal at path, ends the process, and checks that the node settled it.
func CheckLookedAt(t *testing.T, path string, end func()) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`[{"id":"waiting","token":"token","sent":"2026-12-24T12:00:00Z"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	end()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if raw, _ := os.ReadFile(path); strings.Contains(string(raw), `"status":"unconfirmed"`) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("nothing looked at the waiting input after the process ended")
		case <-tick.C:
		}
	}
}
