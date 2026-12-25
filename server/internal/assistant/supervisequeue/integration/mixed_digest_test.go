package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type mixedDigestState struct {
	Queue   map[string][]db.RelayMessage[struct{}, struct{}]
	Pending map[string]struct{ Todo, Key string } `json:"supervise_pending"`
}

func TestMixedDigestDrainsReadyReview(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		if err := checkMixedDigest(t, []bool{false, true}, stopped); err != nil {
			t.Errorf("all_stopped=%t: %v", stopped, err)
		}
	}
}

func TestMixedDigestProgress(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ready := rapid.SliceOfN(rapid.Bool(), 2, 8).Filter(func(xs []bool) bool {
			return slices.Contains(xs, true) && slices.Contains(xs, false)
		}).Draw(rt, "ready")
		if err := checkMixedDigest(t, ready, rapid.Bool().Draw(rt, "stopped")); err != nil {
			rt.Fatal(err)
		}
	})
}

func checkMixedDigest(t *testing.T, ready []bool, stopped bool) (err error) {
	synctest.Test(t, func(t *testing.T) {
		err = drainMixedDigest(t, ready, stopped)
	})
	return err
}

func drainMixedDigest(t *testing.T, ready []bool, stopped bool) error {
	const id = "main-conv"
	now := time.Now().UTC()
	old := now.Add(-7 * time.Hour)
	st := newBacklogStore(false)
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": id})
	main := proto.Session{SessionID: "segment", MachineID: "fallback", Assistant: true, Status: proto.StatusIdle,
		SourceKind: proto.SourceRuntime, SourceInstanceID: proto.HostAgy, Agent: "agy", Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true}}
	logicalrow.ApplyIdentity(&main, true, &db.LogicalConversation{MachineID: "server", SessionID: id}, "fallback", "fallback", false)
	side := proto.Session{SessionID: "side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Archived: true}
	var signals []map[string]any
	for i, ok := range ready {
		todo := fmt.Sprintf("todo_%d", i)
		supervisor, state, kind := id, "pending_review", "review"
		if !ok {
			if stopped {
				state, kind = "", "all_stopped"
			} else {
				supervisor = "side"
			}
		}
		st.todos = append(st.todos, db.TodoRow{ID: todo, Title: "Check " + todo, CreatedAt: old, UpdatedAt: old})
		st.supervision = append(st.supervision, db.TodoSupervisionRow{TodoID: todo, Supervisor: supervisor, State: state, UpdatedAt: old})
		signals = append(signals, map[string]any{"Todo": todo, "Kind": kind, "Key": "key-" + todo, "At": old.Add(time.Duration(i) * time.Minute)})
	}
	// Reviews coalesce at admission. A stopped check can already share a rendered digest.
	initial := signals
	if !stopped {
		initial = signals[:1]
	}
	raw := mustMarshalSignals(t, initial)
	st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{id: {
		{"tool": "supervise", "text": "old digest", "at": old, "queued_at": old, "signals": raw},
		{"tool": "conversation_send", "from": "peer", "text": "peer message", "at": now, "queued_at": now},
	}}})
	svc, hub := newBacklogService(acceptanceUnavailableStore{st}, main, side)
	for i := len(initial); i < len(signals); i++ {
		at := old.Add(time.Duration(i) * time.Minute)
		if _, err := svc.QueueWake(t.Context(), id, "supervise", "", "supervise", "", "updated digest", at, mustMarshalSignals(t, signals[i:i+1])); err != nil {
			return err
		}
		var state mixedDigestState
		if err := json.Unmarshal(st.rawSetting(relaySettingKey), &state); err != nil {
			return err
		}
		q := state.Queue[id]
		if len(q) != 2 || !q[0].QueuedAt.Equal(old) || !q[0].At.Equal(at) || strings.Count(q[0].Signals, `"Todo"`) != i+1 {
			return fmt.Errorf("admission did not coalesce review %d into the aged head", i)
		}
	}
	for range 4 {
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{main}})
		synctest.Wait()
	}
	sends := hub.snapshotSends()
	if len(sends) != 2 || sends[0].SessionID != id || sends[0].Source != proto.SourceSupervision || sends[1].Source != proto.SourceConversation {
		return fmt.Errorf("expected ready reviews then peer, got %d sends, queue=%d, peer delivered=%t, tried_at present=%t", len(sends), queueLenFor(st, id), len(sends) == 1 && sends[0].Source == proto.SourceConversation, strings.Contains(string(st.rawSetting(relaySettingKey)), `"tried_at"`))
	}
	var doc mixedDigestState
	if err := json.Unmarshal(st.rawSetting(relaySettingKey), &doc); err != nil {
		return fmt.Errorf("decode relay state: %v", err)
	}
	pending := map[string]string{}
	for _, g := range doc.Pending {
		pending[g.Todo] = g.Key
	}
	for i, ok := range ready {
		todo := fmt.Sprintf("todo_%d", i)
		wantPending := "key-" + todo
		if ok {
			wantPending = ""
		}
		if strings.Contains(sends[0].Text, "Check "+todo) != ok || pending[todo] != wantPending {
			return fmt.Errorf("wrong disposition for %s: ready=%v pending=%v send=%s", todo, ok, pending, sends[0].Text)
		}
	}
	if queueLenFor(st, id) != 0 {
		return fmt.Errorf("delivered digest left in queue")
	}
	return nil
}

// Reject the atomic split, but allow other writes so a premature send would be visible.
type rejectSplitStore struct {
	acceptanceUnavailableStore
	rejected bool
}

func (s *rejectSplitStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if key == relaySettingKey {
		raw, err := json.Marshal(v)
		if err != nil {
			return 0, false, err
		}
		if strings.Contains(string(raw), `"supervise_pending"`) {
			s.rejected = true
			return 0, false, errors.New("outbox unavailable")
		}
	}
	return s.backlogStore.CompareSettingRevision(ctx, key, rev, v)
}

func TestMixedDigestKeepsOriginalUntilSafe(t *testing.T) {
	for _, tc := range []string{"tracked", "write failure"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC()
				st := &rejectSplitStore{acceptanceUnavailableStore: acceptanceUnavailableStore{newBacklogStore(false)}}
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main"})
				st.todos = []db.TodoRow{{ID: "ready", Title: "Ready"}, {ID: "unknown", Title: "Unknown"}}
				st.supervision = []db.TodoSupervisionRow{{TodoID: "ready", Supervisor: "main", State: "pending_review"}, {TodoID: "unknown", Supervisor: "main"}}
				signals := mustMarshalSignals(t, []map[string]any{{"Todo": "ready", "Kind": "review", "Key": "review", "At": now}, {"Todo": "unknown", "Kind": "all_stopped", "Key": "check", "At": now}})
				head := map[string]any{"tool": "supervise", "text": "original", "at": now, "signals": signals, "once_id": "original-id"}
				if tc == "tracked" {
					head["todo_delivery_id"] = "receipt"
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"main": {head}}})
				row := proto.Session{SessionID: "main", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
				svc, hub := newBacklogService(st, row)
				svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{row}})
				synctest.Wait()
				var state mixedDigestState
				if err := json.Unmarshal(st.rawSetting(relaySettingKey), &state); err != nil {
					t.Fatal(err)
				}
				q := state.Queue["main"]
				if st.rejected != (tc == "write failure") || len(hub.snapshotSends()) != 0 || len(state.Pending) != 0 || len(q) != 1 || q[0].Signals != signals || q[0].OnceID != "original-id" || !q[0].TriedAt.IsZero() {
					t.Fatalf("split escaped the guard: rejected=%t state=%+v", st.rejected, state)
				}
			})
		})
	}
}
