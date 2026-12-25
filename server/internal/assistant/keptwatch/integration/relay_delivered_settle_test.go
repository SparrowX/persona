package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// relayTranscriptHub simulates a node with a durable transcript and injectable delivery reply drops.
type relayTranscriptHub struct {
	mu               sync.Mutex
	sessions         []proto.Session
	transcript       map[string][]proto.Item
	sendMode         map[string]string // "" (ok), "drop_after_write", "drop_before_write", "busy"
	dropRemaining    int
	itemsReads       map[string]int
	assistantSends   map[string]int
	snaps            []assistant.Snapshot
	lastSendByTarget map[string]string
}

func newRelayTranscriptHub(sessions ...proto.Session) *relayTranscriptHub {
	return &relayTranscriptHub{
		sessions:         slices.Clone(sessions),
		transcript:       map[string][]proto.Item{},
		sendMode:         map[string]string{},
		itemsReads:       map[string]int{},
		assistantSends:   map[string]int{},
		lastSendByTarget: map[string]string{},
	}
}

func (h *relayTranscriptHub) setNextSendMode(sid, mode string, count int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendMode[sid] = mode
	h.dropRemaining = count
}

func (h *relayTranscriptHub) setSessions(sessions ...proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions = slices.Clone(sessions)
}

func (h *relayTranscriptHub) transcriptItems(sid string) []proto.Item {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.transcript[sid])
}

func (h *relayTranscriptHub) itemsReadCount(sid string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.itemsReads[sid]
}

func (h *relayTranscriptHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (h *relayTranscriptHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		h.mu.Lock()
		list := slices.Clone(h.sessions)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": list})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, sess := range h.sessions {
			if sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceSessionItems:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		h.itemsReads[in.SessionID]++
		items := slices.Clone(h.transcript[in.SessionID])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items, "has_more": false})
	case assistantwire.DeviceAssistantSend, assistant.DeviceSessionSend:
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			OnceID    string `json:"once_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.assistantSends[in.SessionID]++
		h.lastSendByTarget[in.SessionID] = in.Text
		mode := h.sendMode[in.SessionID]
		if mode != "" && h.dropRemaining > 0 {
			h.dropRemaining--
			if h.dropRemaining == 0 {
				delete(h.sendMode, in.SessionID)
			}
			switch mode {
			case "drop_after_write":
				seq := len(h.transcript[in.SessionID]) + 1
				h.transcript[in.SessionID] = append(h.transcript[in.SessionID], proto.Item{
					ID:   fmt.Sprintf("item-%d#0", seq),
					Seq:  seq,
					Role: "user",
					Kind: proto.KindText,
					Text: in.Text,
					TS:   time.Now().UTC(),
				})
				return nil, context.DeadlineExceeded
			case "drop_before_write":
				return nil, context.DeadlineExceeded
			case "busy":
				return nil, &rpc.Error{Code: "conversation_busy", Message: "conversation is busy"}
			}
		}
		seq := len(h.transcript[in.SessionID]) + 1
		h.transcript[in.SessionID] = append(h.transcript[in.SessionID], proto.Item{
			ID:   fmt.Sprintf("item-%d#0", seq),
			Seq:  seq,
			Role: "user",
			Kind: proto.KindText,
			Text: in.Text,
			TS:   time.Now().UTC(),
		})
		return json.Marshal(map[string]any{"ok": true})
	}
	return json.RawMessage(`{}`), nil
}

func (*relayTranscriptHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (*relayTranscriptHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*relayTranscriptHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*relayTranscriptHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *relayTranscriptHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	h.snaps = append(h.snaps, snap)
	h.mu.Unlock()
	return assistant.SnapshotResult{}, nil
}
func (*relayTranscriptHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*relayTranscriptHub) Tell(string, any) error                                   { return nil }

type relayLaterBackend interface {
	assistant.Store
	keptwatch.LaterStore
}

func newRelaySettleService(t *testing.T, st relayLaterBackend, hub *relayTranscriptHub) *assistant.Service {
	t.Helper()
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	t.Cleanup(svc.Close)
	return svc
}

func openPostgresLaterBackend(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	st, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return st
}

func loadLaterCounts(t *testing.T, st keptwatch.LaterStore, conv string) (items []db.RelayLaterRow, sends []db.RelayLaterSendRow) {
	t.Helper()
	allItems, allSends, err := st.LoadRelayLater(t.Context())
	if err != nil {
		t.Fatalf("LoadRelayLater: %v", err)
	}
	for _, r := range allItems {
		if r.ConversationID == conv {
			items = append(items, r)
		}
	}
	for _, s := range allSends {
		if s.ConversationID == conv {
			sends = append(sends, s)
		}
	}
	return items, sends
}

func queuedCountFor(t *testing.T, st assistant.Store, conv string) int {
	t.Helper()
	var doc struct {
		Queue map[string][]json.RawMessage `json:"queue"`
	}
	if _, err := st.Setting(t.Context(), testRelaySettingKey, &doc); err != nil {
		t.Fatalf("Setting(%q): %v", testRelaySettingKey, err)
	}
	return len(doc.Queue[conv])
}

func countSubstringInTranscript(items []proto.Item, needle string) int {
	n := 0
	for _, it := range items {
		n += strings.Count(it.Text, needle)
	}
	return n
}

func runLostReplyQuietCarryScenarios(t *testing.T, newBackend func(t *testing.T) relayLaterBackend) {
	t.Run("lost_reply_confirmed_via_transcript_settles_later_and_prevents_duplicate", func(t *testing.T) {
		ctx := t.Context()
		st := newBackend(t)
		sessions := []proto.Session{
			{SessionID: "lead-0", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
			{SessionID: "conv-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Receiver"},
		}
		hub := newRelayTranscriptHub(sessions...)
		svc := newRelaySettleService(t, st, hub)

		// 1. Send MSG-0 with wake:false.
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-0","wake":false}`)
		laterRows, sendRows := loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 1 || len(sendRows) != 0 {
			t.Fatalf("after MSG-0: later=%d sends=%d, want 1 and 0", len(laterRows), len(sendRows))
		}

		// 2. Send MSG-1 and drop the reply after the node wrote it to the transcript.
		hub.setNextSendMode("conv-1", "drop_after_write", 1)
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-1","wake":true}`)

		// Before transcript reconciliation: MSG-1 is in transcript carrying MSG-0, queued for confirmation,
		// and both Later and LaterSends still hold the pending carry.
		if got := hub.transcriptItems("conv-1"); len(got) != 1 || !strings.Contains(got[0].Text, "MSG-0") || !strings.Contains(got[0].Text, "MSG-1") {
			t.Fatalf("transcript after lost reply = %+v, want MSG-0 + MSG-1", got)
		}
		laterRows, sendRows = loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 1 || len(sendRows) != 1 {
			t.Fatalf("while in doubt: later=%d sends=%d, want 1 and 1", len(laterRows), len(sendRows))
		}

		// 3. Reconcile from transcript (drainRelays -> lookForRelay -> relayDelivered).
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
		waitUntilDeadline(t, 5*time.Second, func() bool {
			return hub.itemsReadCount("conv-1") >= 1 && queuedCountFor(t, st, "conv-1") == 0
		}, "lookForRelay confirms MSG-1 and retires queue head")

		// Both Later and LaterSends must be settled once relayDelivered confirms MSG-1.
		laterRows, sendRows = loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 0 || len(sendRows) != 0 {
			t.Fatalf("after lookForRelay/relayDelivered: later=%d sends=%d, want 0 and 0", len(laterRows), len(sendRows))
		}

		// 4. Send MSG-2: it must not carry MSG-0 a second time.
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-2","wake":true}`)
		items := hub.transcriptItems("conv-1")
		if len(items) != 2 {
			t.Fatalf("transcript items = %d, want 2", len(items))
		}
		if strings.Contains(items[1].Text, "MSG-0") || !strings.Contains(items[1].Text, "MSG-2") {
			t.Fatalf("MSG-2 transcript item duplicated MSG-0 or missed MSG-2:\n%s", items[1].Text)
		}
		if got := countSubstringInTranscript(items, "MSG-0"); got != 1 {
			t.Fatalf("MSG-0 appeared %d times in transcript, want 1", got)
		}
		laterRows, sendRows = loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 0 || len(sendRows) != 0 {
			t.Fatalf("after MSG-2: later=%d sends=%d, want 0 and 0", len(laterRows), len(sendRows))
		}
	})

	t.Run("concurrent_quiet_arrivals_and_restart_preserve_uncarried_items", func(t *testing.T) {
		ctx := t.Context()
		shortDeadlineFloor(t)
		st := newBackend(t)
		sessions := []proto.Session{
			{SessionID: "lead-0", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
			{SessionID: "conv-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Receiver"},
		}
		hub := newRelayTranscriptHub(sessions...)
		svc := newRelaySettleService(t, st, hub)

		// Enqueue both an explicit wake:false note and a watched wake_by note (non-zero LookBy).
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-0","wake":false}`)
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-WATCHED","wake_by":"1h"}`)

		// Send MSG-1 and drop the reply after write.
		hub.setNextSendMode("conv-1", "drop_after_write", 1)
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-1","wake":true}`)

		// Enqueue two new quiet notes while MSG-1 is unconfirmed.
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-NEW","wake":false}`)
		if rec := postQuiet(svc, "conv-1", `{"text":"EXT-NEW","from_title":"CI","idempotency_key":"ext-new-1"}`); rec.Code != http.StatusAccepted {
			t.Fatalf("postQuiet EXT-NEW: %d %s", rec.Code, rec.Body.String())
		}
		laterRows, sendRows := loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 4 || len(sendRows) != 1 {
			t.Fatalf("before restart: later=%d sends=%d, want 4 and 1", len(laterRows), len(sendRows))
		}

		// Simulate manager restart before transcript confirmation.
		svc.Close()
		restarted := newRelaySettleService(t, st, hub)
		restarted.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
		waitUntilDeadline(t, 5*time.Second, func() bool {
			return hub.itemsReadCount("conv-1") >= 1 && queuedCountFor(t, st, "conv-1") == 0
		}, "restarted manager confirms MSG-1 via lookForRelay")

		// Only the batch carried by MSG-1 (MSG-0, MSG-WATCHED) and its LaterSends row settle;
		// MSG-NEW and EXT-NEW must remain in Later.
		laterRows, sendRows = loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 2 || len(sendRows) != 0 {
			t.Fatalf("after restart settle: later=%d sends=%d, want 2 and 0", len(laterRows), len(sendRows))
		}
		joined := string(laterRows[0].Payload) + "\n" + string(laterRows[1].Payload)
		if !strings.Contains(joined, "MSG-NEW") || !strings.Contains(joined, "EXT-NEW") ||
			strings.Contains(joined, "MSG-0") || strings.Contains(joined, "MSG-WATCHED") {
			t.Fatalf("unexpected remaining Later rows after restart settle:\n%s", joined)
		}

		// MSG-2 carries only MSG-NEW and EXT-NEW, never MSG-0 or MSG-WATCHED.
		deadlineToolSend(t, restarted, "lead-0", `{"id":"conv-1","text":"MSG-2","wake":true}`)
		items := hub.transcriptItems("conv-1")
		if len(items) != 2 {
			t.Fatalf("transcript items = %d, want 2", len(items))
		}
		if !strings.Contains(items[1].Text, "MSG-NEW") || !strings.Contains(items[1].Text, "EXT-NEW") ||
			!strings.Contains(items[1].Text, "MSG-2") ||
			strings.Contains(items[1].Text, "MSG-0") || strings.Contains(items[1].Text, "MSG-WATCHED") {
			t.Fatalf("MSG-2 payload unexpected:\n%s", items[1].Text)
		}
		if countSubstringInTranscript(items, "MSG-0") != 1 || countSubstringInTranscript(items, "MSG-WATCHED") != 1 {
			t.Fatalf("carried quiet messages repeated across transcript: %+v", items)
		}
		laterRows, sendRows = loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 0 || len(sendRows) != 0 {
			t.Fatalf("after MSG-2: later=%d sends=%d, want 0 and 0", len(laterRows), len(sendRows))
		}
	})

	t.Run("undelivered_relay_keeps_quiet_messages_for_next_delivery", func(t *testing.T) {
		ctx := t.Context()
		st := newBackend(t)
		sessions := []proto.Session{
			{SessionID: "lead-0", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
			{SessionID: "conv-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Receiver"},
		}
		hub := newRelayTranscriptHub(sessions...)
		svc := newRelaySettleService(t, st, hub)

		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-0","wake":false}`)

		// Drop before the node writes MSG-1 to the transcript.
		hub.setNextSendMode("conv-1", "drop_before_write", 1)
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-1","wake":true}`)
		if got := hub.transcriptItems("conv-1"); len(got) != 0 {
			t.Fatalf("expected empty transcript on drop_before_write, got %d items", len(got))
		}

		// lookForRelay checks the transcript, finds nothing, and leaves both Later and LaterSends intact.
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
		waitUntilDeadline(t, 5*time.Second, func() bool {
			return hub.itemsReadCount("conv-1") >= 1
		}, "lookForRelay checks empty transcript")

		laterRows, sendRows := loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 1 || len(sendRows) != 1 {
			t.Fatalf("after unconfirmed look: later=%d sends=%d, want 1 and 1", len(laterRows), len(sendRows))
		}

		// MSG-2 is sent while MSG-1 waits on its next look; MSG-0 must still be delivered.
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-2","wake":true}`)
		waitUntilDeadline(t, 5*time.Second, func() bool {
			return len(hub.transcriptItems("conv-1")) >= 1
		}, "MSG-2 delivers carrying MSG-0")
		items := hub.transcriptItems("conv-1")
		if !strings.Contains(items[0].Text, "MSG-0") || !strings.Contains(items[0].Text, "MSG-2") {
			t.Fatalf("undelivered MSG-0 was lost instead of carried by MSG-2:\n%s", items[0].Text)
		}
	})

	t.Run("concurrent_quiet_writes_during_transcript_confirmation", func(t *testing.T) {
		ctx := t.Context()
		st := newBackend(t)
		sessions := []proto.Session{
			{SessionID: "lead-0", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
			{SessionID: "conv-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Receiver"},
		}
		hub := newRelayTranscriptHub(sessions...)
		svc := newRelaySettleService(t, st, hub)

		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-CARRIED","wake":false}`)
		hub.setNextSendMode("conv-1", "drop_after_write", 1)
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-1","wake":true}`)

		const writers = 6
		var wg sync.WaitGroup
		wg.Add(writers + 1)
		for i := range writers {
			go func(idx int) {
				defer wg.Done()
				rec := postQuietAs(svc, "conv-1", fmt.Sprintf("dev-%d", idx),
					fmt.Sprintf(`{"text":"CONCURRENT-%d","from_title":"W%d","idempotency_key":"conc-%d"}`, idx, idx, idx))
				if rec.Code != http.StatusAccepted {
					t.Errorf("concurrent post %d: %d %s", idx, rec.Code, rec.Body.String())
				}
			}(i)
		}
		go func() {
			defer wg.Done()
			svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
		}()
		wg.Wait()

		waitUntilDeadline(t, 5*time.Second, func() bool {
			return hub.itemsReadCount("conv-1") >= 1 && queuedCountFor(t, st, "conv-1") == 0
		}, "transcript confirmation settles MSG-1 under concurrent writes")

		laterRows, sendRows := loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != writers || len(sendRows) != 0 {
			t.Fatalf("after concurrent settle: later=%d sends=%d, want %d and 0", len(laterRows), len(sendRows), writers)
		}

		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-2","wake":true}`)
		items := hub.transcriptItems("conv-1")
		if len(items) != 2 {
			t.Fatalf("transcript items = %d, want 2", len(items))
		}
		if countSubstringInTranscript(items, "MSG-CARRIED") != 1 {
			t.Fatalf("MSG-CARRIED count = %d, want 1", countSubstringInTranscript(items, "MSG-CARRIED"))
		}
		for i := range writers {
			marker := fmt.Sprintf("CONCURRENT-%d", i)
			if !strings.Contains(items[1].Text, marker) {
				t.Fatalf("MSG-2 missing concurrent quiet message %s:\n%s", marker, items[1].Text)
			}
		}
	})

	t.Run("lost_reply_on_promoted_notice_settles_quiet_carry", func(t *testing.T) {
		ctx := t.Context()
		st := newBackend(t)
		busySessions := []proto.Session{
			{SessionID: "lead-0", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
			{SessionID: "conv-1", MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Receiver"},
		}
		idleSessions := []proto.Session{
			{SessionID: "lead-0", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"},
			{SessionID: "conv-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Receiver"},
		}
		hub := newRelayTranscriptHub(busySessions...)
		svc := newRelaySettleService(t, st, hub)

		// Promote one kept note into Queue[conv-1] as a keptwatch.Tool notice (which takes an early-return branch
		// in relayDelivered before conversation_send hop tracking).
		if rec := postQuiet(svc, "conv-1", `{"text":"PROMOTED-NOTICE","from_title":"CI","idempotency_key":"promo-1"}`); rec.Code != http.StatusAccepted {
			t.Fatalf("postQuiet PROMOTED-NOTICE: %d %s", rec.Code, rec.Body.String())
		}
		if res := deliverRequest(svc, "conv-1", "full"); res.Code != http.StatusOK {
			t.Fatalf("deliverRequest: %d %s", res.Code, res.Body.String())
		}

		// Queue a fresh wake:false note that will ride along on the promoted notice when conv-1 goes idle.
		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-RIDING-NOTICE","wake":false}`)

		// Drain while dropping the reply after the node writes it to the transcript.
		hub.setSessions(idleSessions...)
		hub.setNextSendMode("conv-1", "drop_after_write", 1)
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: idleSessions})
		waitUntilDeadline(t, 5*time.Second, func() bool {
			return hub.itemsReadCount("conv-1") >= 1 && queuedCountFor(t, st, "conv-1") == 0
		}, "promoted notice confirmed in transcript")

		// Even on the early-return keptwatch.Tool path, relayDelivered must settle Later and LaterSends.
		laterRows, sendRows := loadLaterCounts(t, st, "conv-1")
		if len(laterRows) != 0 || len(sendRows) != 0 {
			t.Fatalf("after notice relayDelivered: later=%d sends=%d, want 0 and 0", len(laterRows), len(sendRows))
		}

		deadlineToolSend(t, svc, "lead-0", `{"id":"conv-1","text":"MSG-AFTER-NOTICE","wake":true}`)
		items := hub.transcriptItems("conv-1")
		if len(items) != 2 || countSubstringInTranscript(items, "MSG-RIDING-NOTICE") != 1 {
			t.Fatalf("quiet note riding notice repeated or lost: items=%+v", items)
		}
	})
}

func TestRelayDeliveredSettlesQuietCarryInMemory(t *testing.T) {
	runLostReplyQuietCarryScenarios(t, func(t *testing.T) relayLaterBackend {
		return newInstrumentedLaterStore()
	})
}

func TestRelayDeliveredSettlesQuietCarryPostgres(t *testing.T) {
	runLostReplyQuietCarryScenarios(t, func(t *testing.T) relayLaterBackend {
		return openPostgresLaterBackend(t)
	})
}
