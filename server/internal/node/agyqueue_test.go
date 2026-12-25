//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func waitAgyQueueIdle(t *testing.T, n *Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := n.agyQueues.WaitIdle(ctx); err != nil {
		t.Fatalf("waiting for agy queue polls to settle: %v", err)
	}
}

func TestAgyBusyQueueLifecycleAndClear(t *testing.T) {
	n, f, home := herdrNode(t)
	n.agyQueues.SetPollEvery(time.Hour)
	hub := withFakeHub(t, n)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")

	const prompt = "Also run the linter at the end of this turn"
	var mu sync.Mutex
	screen := "  Running tests...\n"
	f.handle("pane.read", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"read": map[string]any{"text": screen}}
	})
	f.handle("agent.prompt", func(map[string]any) any {
		mu.Lock()
		screen = "  Running tests...\nAlso run the linter... (alt+m to send immediately)\n"
		mu.Unlock()
		return map[string]any{}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": agyTestRow, "text": prompt, "client_msg_id": "msg-queued-1"})
	if err != nil {
		t.Fatalf("busy agy send failed: %v", err)
	}
	if res["ok"] != true || res["queued"] != true {
		t.Fatalf("busy agy send response = %#v, want ok=true queued=true", res)
	}
	cliWait(t, "the queued send's report (autonomy/taint)", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return slices.Equal(hub.byEvent["session.turn"], []string{`{"session_id":"` + agyTestRow + `","client_msg_id":"msg-queued-1","queued":true}`})
	})

	findRow := func() *proto.Session {
		for _, s := range listSessions(t, n) {
			if s.SessionID == agyTestRow {
				row := s
				return &row
			}
		}
		return nil
	}

	row := findRow()
	if row == nil {
		t.Fatal("missing agy row")
	}
	if row.Capabilities == nil || row.Capabilities.QueueSendNow == nil || !*row.Capabilities.QueueSendNow ||
		row.Capabilities.QueueEdit == nil || *row.Capabilities.QueueEdit {
		t.Fatalf("unexpected agy queue capabilities: %+v", row.Capabilities)
	}
	// Full prompt is surfaced and deduplicated against the truncated screen preview.
	if !slices.Equal(row.Queued, []string{prompt}) {
		t.Fatalf("Session.Queued = %q, want [%q]", row.Queued, prompt)
	}

	// Once agy consumes the message and writes USER_INPUT to transcript.jsonl, Session.Queued clears cleanly.
	line := fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), prompt)
	if err := os.WriteFile(file, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	screen = "  Running linter...\n"
	mu.Unlock()
	if row = findRow(); len(row.Queued) != 0 {
		t.Fatalf("Session.Queued after USER_INPUT consume = %q, want empty", row.Queued)
	}
	items, _ := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 1 || items[0].ClientMsgID != "msg-queued-1" {
		t.Fatalf("consumed queued item = %+v, want client_msg_id=%q", items, "msg-queued-1")
	}
}

func TestAgyQueueClearsOnIdleAndSendNow(t *testing.T) {
	defer func(w time.Duration) { sendNowWait = w }(sendNowWait)
	sendNowWait = 600 * time.Millisecond

	n, f, home := herdrNode(t)
	n.agyQueues.SetPollEvery(20 * time.Millisecond)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)

	var mu sync.Mutex
	screen := "  Working...\nTyped in terminal... (alt+m to send immediately)\n"
	f.handle("pane.read", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"read": map[string]any{"text": screen}}
	})
	var keys []string
	f.handle("pane.send_keys", func(p map[string]any) any {
		mu.Lock()
		if ks, ok := p["keys"].([]any); ok {
			for _, k := range ks {
				if s, ok := k.(string); ok {
					keys = append(keys, s)
				}
			}
		}
		screen = "  Working...\n"
		mu.Unlock()
		return map[string]any{}
	})

	// Background screen poll picks up a queued message typed directly in the terminal.
	waitFor(t, "terminal-typed agy queued message", func() bool {
		for _, s := range listSessions(t, n) {
			if s.SessionID == agyTestRow && slices.Equal(s.Queued, []string{"Typed in terminal..."}) {
				return true
			}
		}
		return false
	})

	// session.queue.send_now dispatches alt+m and clears Session.Queued.
	if _, err := request(t, n, "session.queue.send_now", map[string]any{"session_id": agyTestRow}); err != nil {
		t.Fatalf("session.queue.send_now on agy: %v", err)
	}
	mu.Lock()
	gotKeys := slices.Clone(keys)
	mu.Unlock()
	if !slices.Equal(gotKeys, []string{"alt+m"}) {
		t.Fatalf("send_now keys = %q, want [alt+m]", gotKeys)
	}
	for _, s := range listSessions(t, n) {
		if s.SessionID == agyTestRow && len(s.Queued) != 0 {
			t.Fatalf("Session.Queued after send_now = %q, want empty", s.Queued)
		}
	}

	// Returning to idle also clears any tracked queued entries cleanly.
	n.recordAgyQueued(agyTestRow, agyTestPane, "Follow up while busy", nil, []string{"Follow up..."})
	a["agent_status"] = proto.StatusIdle
	seedAgents(t, n, f, a)
	for _, s := range listSessions(t, n) {
		if s.SessionID == agyTestRow && len(s.Queued) != 0 {
			t.Fatalf("Session.Queued while idle = %q, want empty", s.Queued)
		}
	}
}

func appendAgyTranscriptStep(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	line := fmt.Sprintf(`{"step_index":1,"source":"ASSISTANT","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`+"\n",
		time.Now().UTC().Format(time.RFC3339Nano), content)
	_, writeErr := f.WriteString(line)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func listSessionsErr(n *Node) ([]proto.Session, error) {
	res, err := n.handle(context.Background(), "sessions.list", json.RawMessage(`{}`))
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return nil, err
	}
	return payload.Sessions, nil
}

// Concurrent sessions.list / agyQueuedFor calls on a busy agy pane must not race on shared
// tracked-item watch initialization or agySendWatch file-offset state (#16129).
func TestAgyQueuedForConcurrentWatchAccess(t *testing.T) {
	t.Run("concurrent_lazy_watch_init_and_took", func(t *testing.T) {
		n, f, home := herdrNode(t)
		n.agyQueues.SetPollEvery(time.Hour)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")

		const prompt = "Also run the linter at the end of this turn"
		var screenMu sync.Mutex
		screen := "  Running tests...\nAlso run the linter... (alt+m to send immediately)\n"
		f.handle("pane.read", func(map[string]any) any {
			screenMu.Lock()
			defer screenMu.Unlock()
			return map[string]any{"read": map[string]any{"text": screen}}
		})

		n.recordAgyQueued(agyTestRow, agyTestPane, prompt, nil, []string{"Also run the linter..."})

		start := make(chan struct{})
		errCh := make(chan error, 1)
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range 12 {
					_ = n.agyQueuedFor(agyTestRow, agyTestPane)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 12 {
				if err := appendAgyTranscriptStep(file, fmt.Sprintf("progress step %d", i)); err != nil {
					errCh <- err
					return
				}
			}
		}()
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}

		// Unconsumed follow-up must still be tracked (not falsely marked lost by concurrent offset races).
		if got := n.agyQueuedFor(agyTestRow, agyTestPane); !slices.Equal(got, []string{prompt}) {
			t.Fatalf("agyQueuedFor() after concurrent transcript growth = %q, want [%q]", got, prompt)
		}

		// Appending the matching USER_INPUT consumes and clears the queued prompt cleanly.
		userLine := fmt.Sprintf(`{"step_index":99,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), prompt)
		fp, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fp.WriteString(userLine); err != nil {
			_ = fp.Close()
			t.Fatal(err)
		}
		if err := fp.Close(); err != nil {
			t.Fatal(err)
		}
		screenMu.Lock()
		screen = "  Running linter...\n"
		screenMu.Unlock()
		if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
			t.Fatalf("agyQueuedFor() after USER_INPUT consume = %q, want empty", got)
		}
		waitAgyQueueIdle(t, n)
	})

	t.Run("concurrent_list_sessions_with_watch_and_transcript_growth", func(t *testing.T) {
		n, f, home := herdrNode(t)
		n.agyQueues.SetPollEvery(time.Hour)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")

		const prompt = "Check the diff when this turn finishes"
		f.handle("pane.read", func(map[string]any) any {
			return map[string]any{"read": map[string]any{"text": "  Working...\nCheck the diff... (alt+m to send immediately)\n"}}
		})

		watch := n.watchAgySend(agyTestRow, agyTestPane, prompt, time.Now())
		if watch == nil {
			t.Fatal("watchAgySend returned nil")
		}
		n.recordAgyQueued(agyTestRow, agyTestPane, prompt, watch, []string{"Check the diff..."})

		start := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 7)
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range 8 {
					sessions, err := listSessionsErr(n)
					if err != nil {
						errCh <- err
						return
					}
					found := false
					for _, s := range sessions {
						if s.SessionID == agyTestRow {
							found = true
							if !slices.Equal(s.Queued, []string{prompt}) {
								errCh <- fmt.Errorf("Session.Queued = %q, want [%q]", s.Queued, prompt)
								return
							}
						}
					}
					if !found {
						errCh <- fmt.Errorf("missing session %q in sessions.list", agyTestRow)
						return
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 12 {
				if err := appendAgyTranscriptStep(file, fmt.Sprintf("working step %d", i)); err != nil {
					errCh <- err
					return
				}
			}
		}()
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}

func TestAgyQueueResetsOnConversationSwitch(t *testing.T) {
	userStep := func(text string) string {
		return fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), text)
	}

	t.Run("first_conversation_bind_preserves_queue", func(t *testing.T) {
		n, f, home := herdrNode(t)
		n.agyQueues.SetPollEvery(time.Hour)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		_ = agyTestFile(t, n.agyDataRoot(), agyTestID, userStep("first conv"))

		// Pane starts without a reported conversation UUID yet.
		a := agyTestAgent(agyTestPane, home, "")
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		f.handle("pane.read", func(map[string]any) any {
			return map[string]any{"read": map[string]any{"text": "  Working...\nFirst queued prompt... (alt+m to send immediately)\n"}}
		})
		n.recordAgyQueued(agyTestRow, agyTestPane, "First queued prompt", nil, []string{"First queued prompt..."})

		// Once the first conversation UUID binds, the already-queued prompt must be preserved.
		aWithConv := agyTestAgent(agyTestPane, home, agyTestID)
		aWithConv["agent_status"] = proto.StatusWorking
		f.reply("session.snapshot", snapshot(nil, nil, []any{aWithConv}, nil))
		rows := listSessions(t, n)
		found := false
		for _, s := range rows {
			if s.SessionID == agyTestRow {
				found = true
				if !slices.Equal(s.Queued, []string{"First queued prompt"}) {
					t.Fatalf("Session.Queued after initial conversation bind = %q, want [First queued prompt]", s.Queued)
				}
			}
		}
		if !found {
			t.Fatalf("missing session %q", agyTestRow)
		}
	})
}

func TestAgyQueuePrunesLostWatchOnFirstPass(t *testing.T) {
	n, f, home := herdrNode(t)
	n.agyQueues.SetPollEvery(time.Hour)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")
	if err := appendAgyTranscriptStep(file, "initial content before rewind"); err != nil {
		t.Fatal(err)
	}
	f.handle("pane.read", func(map[string]any) any {
		return map[string]any{"read": map[string]any{"text": "  Working...\n"}}
	})

	const prompt = "Follow up before rewind"
	watch := n.watchAgySend(agyTestRow, agyTestPane, prompt, time.Now())
	if watch == nil || watch.off == 0 {
		t.Fatalf("expected watch with non-zero offset, got %+v", watch)
	}
	n.recordAgyQueued(agyTestRow, agyTestPane, prompt, watch, []string{"Follow up before rewind..."})

	// Truncate/rewind the transcript so watch.took() marks watch.lost = true and returns false.
	if err := os.Truncate(file, 0); err != nil {
		t.Fatal(err)
	}
	if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
		t.Fatalf("first agyQueuedFor() after transcript rewind = %q, want empty", got)
	}
	waitAgyQueueIdle(t, n)
}
