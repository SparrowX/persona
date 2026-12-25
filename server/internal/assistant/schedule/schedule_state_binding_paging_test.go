package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type rawHistoryResponse struct {
	Items         []proto.Item
	HasMore       *bool
	Partial       bool
	Fallback      bool
	History       string
	NextBeforeSeq int
	Err           error
}

type pagedStateTestHost struct {
	*transientTestHost
	mu               sync.Mutex
	historyHandler   func(ctx context.Context, machine, sid string, turns, limit, beforeSeq int) rawHistoryResponse
	lastTurnOverride func(ctx context.Context, machine, sid string) ([]proto.Item, bool)
	onSession        func(proto.Session)
	storeOverride    platform.Store
	rpcCalls         int
	logs             []string
}

func (h *pagedStateTestHost) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	sess, ok := h.transientTestHost.Session(ctx, machine, sid)
	h.mu.Lock()
	cb := h.onSession
	h.mu.Unlock()
	if ok && cb != nil {
		cb(sess)
	}
	return sess, ok
}

func (h *pagedStateTestHost) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	h.mu.Lock()
	h.logs = append(h.logs, msg)
	h.mu.Unlock()
	h.transientTestHost.Logf("%s", msg)
}

func (h *pagedStateTestHost) logText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.logs, "\n")
}

func (h *pagedStateTestHost) Store() platform.Store {
	if h.storeOverride != nil {
		return h.storeOverride
	}
	return h.transientTestHost.Store()
}

func (h *pagedStateTestHost) LastTurnItems(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	if h.lastTurnOverride != nil {
		return h.lastTurnOverride(ctx, machine, sid)
	}
	return h.transientTestHost.LastTurnItems(ctx, machine, sid)
}

func (h *pagedStateTestHost) Call(ctx context.Context, machine, method string, params any, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return h.transientTestHost.Call(ctx, machine, method, params, out)
	}
	h.mu.Lock()
	handler := h.historyHandler
	h.mu.Unlock()
	if handler == nil {
		return h.transientTestHost.Call(ctx, machine, method, params, out)
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var p struct {
		SessionID string `json:"session_id"`
		Turns     int    `json:"turns"`
		Limit     int    `json:"limit"`
		BeforeSeq int    `json:"before_seq"`
	}
	_ = json.Unmarshal(rawParams, &p)
	h.mu.Lock()
	h.rpcCalls++
	h.mu.Unlock()
	resp := handler(ctx, machine, p.SessionID, p.Turns, p.Limit, p.BeforeSeq)
	if resp.Err != nil {
		return resp.Err
	}
	payload := map[string]any{
		"items":    resp.Items,
		"partial":  resp.Partial,
		"fallback": resp.Fallback,
	}
	if resp.HasMore != nil {
		payload["has_more"] = *resp.HasMore
	}
	if resp.History != "" {
		payload["history"] = resp.History
	}
	if resp.NextBeforeSeq > 0 {
		payload["next_before_seq"] = resp.NextBeforeSeq
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (h *pagedStateTestHost) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rpcCalls
}

type hookedScheduleStore struct {
	*flakyScheduleStore
	onSetting func(key string)
}

func (s *hookedScheduleStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.onSetting != nil {
		s.onSetting(key)
	}
	return s.flakyScheduleStore.Setting(ctx, key, out)
}

func newPagedStateHarness(t *testing.T, taskID string, store platform.Store) (*Component, *pagedStateTestHost, *platformtest.FakeBase) {
	t.Helper()
	c, baseHost, base := newTransientHarness(t, taskID, t.Context())
	host := &pagedStateTestHost{transientTestHost: baseHost, storeOverride: store}
	c.host = host
	return c, host, base
}

func boolPtr(v bool) *bool { return &v }

func patrolPromptItem(id string, seq int, runID, key string, at time.Time) proto.Item {
	task := Task{
		ID:           "patrol-alpha",
		Title:        "Synthetic Patrol",
		Prompt:       "Check synthetic cursor.",
		Repeat:       RepeatInterval,
		EveryMinutes: 30,
		StateRunKey:  key,
		promptRunID:  runID,
	}
	body := TaskPrompt(task, at, at, time.UTC, false, false, true)
	if key == "" {
		body = "Scheduled patrol turn without inline key."
	}
	text := prompts.MessageSourceText(body, TaskMessageSource(task))
	return proto.Item{ID: id, Seq: seq, TS: at, Role: "user", Kind: proto.KindText, Text: text}
}

// TestScheduleStateSetLiveRoundBindingOnIncompletePage verifies explicit (machine, session, task, runID) binding
// when the recent history page is incomplete and cannot find the run's prompt.
func TestScheduleStateSetLiveRoundBindingOnIncompletePage(t *testing.T) {
	now := time.Now().UTC()
	c, host, _ := newPagedStateHarness(t, "task-alpha", nil)
	host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
		return rawHistoryResponse{
			Items:   []proto.Item{{ID: "u-recent", Seq: 20, Role: "user", Kind: proto.KindText, Text: "follow-up tool output"}},
			HasMore: boolPtr(true),
		}
	}

	boundKey := c.OpenTaskStateDraftFor("task-alpha", "run_alpha_1")
	unboundKey := c.OpenTaskStateDraft()
	c.noteRunRound("mac", "chat-alpha", "task-alpha", "", "run_alpha_1", now)

	t.Run("matching live round stages state", func(t *testing.T) {
		res, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-alpha", stateSetArgs(boundKey, "cursor-bound"))
		if err != nil || !strings.Contains(res, "not yet saved") {
			t.Fatalf("expected matching live round to stage state, got (%q, %v)", res, err)
		}
		draft, ok := c.currentTaskStateDraft(boundKey)
		if !ok || draft.Text != "cursor-bound" || draft.Machine != "mac" || draft.Session != "chat-alpha" ||
			draft.TaskID != "task-alpha" || draft.RunID != "run_alpha_1" {
			t.Fatalf("unexpected staged draft: %+v (ok=%v)", draft, ok)
		}
	})

	t.Run("wrong machine is rejected", func(t *testing.T) {
		if _, err := c.ToolScheduleStateSet(t.Context(), "other-mac", "chat-alpha", stateSetArgs(boundKey, "bad")); err == nil {
			t.Fatal("wrong machine was accepted by run binding")
		}
	})

	t.Run("wrong session is rejected", func(t *testing.T) {
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-other", stateSetArgs(boundKey, "bad")); err == nil {
			t.Fatal("wrong session was accepted by run binding")
		}
	})

	t.Run("unbound draft is rejected", func(t *testing.T) {
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-alpha", stateSetArgs(unboundKey, "bad")); err == nil {
			t.Fatal("unbound draft was accepted by run binding")
		}
	})

	t.Run("mismatched runID in LiveRound is rejected", func(t *testing.T) {
		staleKey := c.OpenTaskStateDraftFor("task-alpha", "run_alpha_older")
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-alpha", stateSetArgs(staleKey, "bad")); err == nil {
			t.Fatal("mismatched runID was accepted by run binding")
		}
	})

	t.Run("mismatched taskID in LiveRound is rejected", func(t *testing.T) {
		otherTaskKey := c.OpenTaskStateDraftFor("task-beta", "run_alpha_1")
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-alpha", stateSetArgs(otherTaskKey, "bad")); err == nil {
			t.Fatal("mismatched taskID was accepted by run binding")
		}
	})

	t.Run("ended round is rejected", func(t *testing.T) {
		c.EndRound("mac", "chat-alpha", "task-alpha")
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-alpha", stateSetArgs(boundKey, "after-end")); err == nil {
			t.Fatal("ended round was accepted by run binding")
		}
	})
}

// TestScheduleStateSetMultiRoundPersistedRunFallback verifies that when multiple live rounds share one session,
// fallback checks persisted run records strictly requiring same machine, same session, open/in-flight phase, and
// latest run for that task.
func TestScheduleStateSetMultiRoundPersistedRunFallback(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name      string
		runs      []ScheduleRun
		failStore bool
		wantOK    bool
	}{
		{
			name: "running latest run on same machine and session succeeds",
			runs: []ScheduleRun{
				{ID: "run_alpha_old", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now.Add(-time.Hour), Phase: assistantwire.ScheduleSucceeded},
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleRunning},
				{ID: "run_beta_cur", RefID: "task-beta", MachineID: "mac", SessionID: "shared-chat", At: now.Add(time.Second), Phase: assistantwire.ScheduleRunning},
			},
			wantOK: true,
		},
		{
			name: "accepted latest run on same machine and session succeeds",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleAccepted},
			},
			wantOK: true,
		},
		{
			name: "wrong machine rejected",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "other-mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleRunning},
			},
			wantOK: false,
		},
		{
			name: "wrong session rejected",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "other-chat", At: now, Phase: assistantwire.ScheduleRunning},
			},
			wantOK: false,
		},
		{
			name: "settled succeeded run rejected",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleSucceeded},
			},
			wantOK: false,
		},
		{
			name: "unconfirmed run rejected",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleUnconfirmed},
			},
			wantOK: false,
		},
		{
			name: "superseded by newer run of same task rejected",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleRunning},
				{ID: "run_alpha_newer", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now.Add(time.Second), Phase: assistantwire.ScheduleAccepted},
			},
			wantOK: false,
		},
		{
			name: "equal timestamp later append for same task rejected",
			runs: []ScheduleRun{
				{ID: "run_alpha_cur", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleRunning},
				{ID: "run_alpha_tie_newer", RefID: "task-alpha", MachineID: "mac", SessionID: "shared-chat", At: now, Phase: assistantwire.ScheduleRunning},
			},
			wantOK: false,
		},
		{
			name:      "store read failure fails closed",
			failStore: true,
			wantOK:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &flakyScheduleStore{data: map[string][]byte{}}
			if len(tc.runs) > 0 {
				if err := store.PutSetting(t.Context(), RunsKey, tc.runs); err != nil {
					t.Fatal(err)
				}
			}
			store.failReads(tc.failStore)

			c, host, _ := newPagedStateHarness(t, "task-alpha", store)
			host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
				return rawHistoryResponse{
					Items:   []proto.Item{{ID: "u-tail", Seq: 30, Role: "user", Kind: proto.KindText, Text: "recent turn"}},
					HasMore: boolPtr(true),
				}
			}
			key := c.OpenTaskStateDraftFor("task-alpha", "run_alpha_cur")
			// Two live rounds in the same session cause LiveRound to return false and trigger persisted fallback.
			c.noteRunRound("mac", "shared-chat", "task-alpha", "", "run_alpha_cur", now)
			c.noteRunRound("mac", "shared-chat", "task-beta", "", "run_beta_cur", now)
			if _, single := c.LiveRound("mac", "shared-chat", now); single {
				t.Fatal("expected LiveRound to be ambiguous with two concurrent rounds in one session")
			}

			_, err := c.ToolScheduleStateSet(t.Context(), "mac", "shared-chat", stateSetArgs(key, "multi-round-cursor"))
			if tc.wantOK && err != nil {
				t.Fatalf("expected staging to succeed, got error: %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("expected staging to be rejected, but it succeeded")
			}
		})
	}
}

// TestScheduleStateSetSupersededPageCoveringNewestItemRejectsEvenWhenLiveRoundMatches enforces #9043:
// when the history page covers the newest item and proves a newer scheduled prompt superseded this run,
// schedule_state_set must reject even when LiveRound still matches the old draft.
func TestScheduleStateSetSupersededPageCoveringNewestItemRejectsEvenWhenLiveRoundMatches(t *testing.T) {
	now := time.Now().UTC()
	for _, hasMore := range []bool{false, true} {
		t.Run(fmt.Sprintf("has_more=%t", hasMore), func(t *testing.T) {
			c, host, _ := newPagedStateHarness(t, "patrol-alpha", nil)
			oldKey := c.OpenTaskStateDraftFor("patrol-alpha", "run_old")
			newKey := c.OpenTaskStateDraftFor("patrol-alpha", "run_new")
			// Intentionally keep LiveRound bound to run_old to prove the page check overrides it on supersession.
			c.noteRunRound("mac", "chat-reused", "patrol-alpha", "", "run_old", now)

			newest := proto.Item{ID: "a-newest", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "newer reply"}
			newerPrompt := patrolPromptItem("u-new-prompt", 11, "run_new", newKey, now.Add(time.Minute))
			host.historyHandler = func(_ context.Context, _, _ string, _, limit, _ int) rawHistoryResponse {
				if limit == 1 {
					return rawHistoryResponse{Items: []proto.Item{newest}, HasMore: boolPtr(false)}
				}
				return rawHistoryResponse{
					Items:   []proto.Item{newerPrompt, newest},
					HasMore: boolPtr(hasMore),
				}
			}

			if !c.newestItemInPage(t.Context(), "mac", "chat-reused", []proto.Item{newerPrompt, newest}) {
				t.Fatal("test fixture page must cover the newest item")
			}
			_, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-reused", stateSetArgs(oldKey, "stale-write"))
			if err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
				t.Fatalf("expected superseded page covering newest item to reject despite matching LiveRound, got %v", err)
			}
			draft, ok := c.currentTaskStateDraft(oldKey)
			if !ok || draft.Session != "" || draft.Text != "" {
				t.Fatalf("rejected superseded call mutated draft: %+v", draft)
			}
		})
	}

	t.Run("superseded by Source.ScheduleRunID without inline key still rejects", func(t *testing.T) {
		c, host, _ := newPagedStateHarness(t, "patrol-alpha", nil)
		oldKey := c.OpenTaskStateDraftFor("patrol-alpha", "run_old")
		c.noteRunRound("mac", "chat-reused", "patrol-alpha", "", "run_old", now)

		newest := proto.Item{ID: "a-newest-2", Seq: 15, Role: "assistant", Kind: proto.KindText, Text: "reply"}
		newerPrompt := patrolPromptItem("u-new-runid", 14, "run_new", "", now.Add(time.Minute))
		host.historyHandler = func(_ context.Context, _, _ string, _, limit, _ int) rawHistoryResponse {
			if limit == 1 {
				return rawHistoryResponse{Items: []proto.Item{newest}, HasMore: boolPtr(false)}
			}
			return rawHistoryResponse{
				Items:   []proto.Item{newerPrompt, newest},
				HasMore: boolPtr(true),
			}
		}
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-reused", stateSetArgs(oldKey, "stale-write")); err == nil {
			t.Fatal("superseded Source.ScheduleRunID prompt was accepted despite matching LiveRound")
		}
	})
}

// TestScheduleStateSetCompletePageWithoutPromptStillRejectsEvenWhenLiveRoundMatches confirms run binding does not
// bypass #9043 when the node explicitly proved the page is complete (has_more=false, not partial/fallback).
func TestScheduleStateSetCompletePageWithoutPromptStillRejectsEvenWhenLiveRoundMatches(t *testing.T) {
	now := time.Now().UTC()
	c, host, _ := newPagedStateHarness(t, "task-alpha", nil)
	key := c.OpenTaskStateDraftFor("task-alpha", "run_alpha_1")
	c.noteRunRound("mac", "chat-complete", "task-alpha", "", "run_alpha_1", now)

	host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
		return rawHistoryResponse{
			Items:   []proto.Item{{ID: "u-plain", Seq: 1, Role: "user", Kind: proto.KindText, Text: "ordinary message"}},
			HasMore: boolPtr(false),
		}
	}

	if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-complete", stateSetArgs(key, "cursor")); err == nil {
		t.Fatal("complete page without scheduled prompt must reject even when LiveRound matches")
	}
}

// TestScheduleStateSetOmittedHasMoreTreatedAsUnknown verifies rolling-upgrade handling for older nodes that do not
// include the has_more JSON field.
func TestScheduleStateSetOmittedHasMoreTreatedAsUnknown(t *testing.T) {
	now := time.Now().UTC()
	c, host, _ := newPagedStateHarness(t, "task-alpha", nil)
	host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
		// HasMore is nil -> "has_more" omitted from JSON response, simulating an older node.
		return rawHistoryResponse{
			Items:   []proto.Item{{ID: "u-old-node", Seq: 10, Role: "user", Kind: proto.KindText, Text: "recent turn"}},
			HasMore: nil,
		}
	}

	h := c.readTaskStateHistory(t.Context(), "mac", "chat-legacy")
	if !h.read || h.hasMoreKnown || h.complete() || h.incomplete() {
		t.Fatalf("omitted has_more must be unknown (not complete, not proven incomplete), got %+v", h)
	}

	// Without a bound live round, rejection logs history_has_more=unknown and never leaks the key.
	unboundKey := c.OpenTaskStateDraft()
	if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-legacy", stateSetArgs(unboundKey, "cursor")); err == nil {
		t.Fatal("unbound draft on legacy node without prompt was accepted")
	}
	logs := host.logText()
	if !strings.Contains(logs, "history_has_more=unknown") {
		t.Fatalf("expected rejection log to record history_has_more=unknown:\n%s", logs)
	}
	if strings.Contains(logs, unboundKey) {
		t.Fatalf("rejection log leaked run key:\n%s", logs)
	}

	// With explicit live-round binding, omitted has_more is not misclassified as complete, so staging succeeds.
	boundKey := c.OpenTaskStateDraftFor("task-alpha", "run_legacy_1")
	c.noteRunRound("mac", "chat-legacy", "task-alpha", "", "run_legacy_1", now)
	if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-legacy", stateSetArgs(boundKey, "legacy-cursor")); err != nil {
		t.Fatalf("bound live round on legacy node with omitted has_more failed: %v", err)
	}

	// Even when has_more is omitted, a superseding prompt on the page still rejects despite matching LiveRound.
	otherKey := c.OpenTaskStateDraftFor("task-alpha", "run_legacy_2")
	host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
		return rawHistoryResponse{
			Items: []proto.Item{
				patrolPromptItem("u-legacy-new", 11, "run_legacy_2", otherKey, now.Add(time.Minute)),
				{ID: "a-legacy-new", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "newer reply"},
			},
			HasMore: nil,
		}
	}
	if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-legacy", stateSetArgs(boundKey, "stale-legacy")); err == nil {
		t.Fatal("superseded prompt on legacy node was accepted despite matching LiveRound")
	}
}

// TestScheduleStateSetLockOrderingNoDeadlockAndRace verifies under -race that history RPC and DB reads execute
// outside c.sched.Mu, liveRoundLocked/draft lookup/write happen in one critical section without self-deadlock,
// and concurrent round teardown prevents TOCTOU staging.
func TestScheduleStateSetLockOrderingNoDeadlockAndRace(t *testing.T) {
	now := time.Now().UTC()
	baseStore := &flakyScheduleStore{data: map[string][]byte{}}
	runs := []ScheduleRun{
		{ID: "run_race_1", RefID: "task-alpha", MachineID: "mac", SessionID: "chat-race", At: now, Phase: assistantwire.ScheduleRunning},
	}
	if err := baseStore.PutSetting(t.Context(), RunsKey, runs); err != nil {
		t.Fatal(err)
	}

	var comp *Component
	rpcEntered := make(chan struct{})
	rpcRelease := make(chan struct{})
	dbEntered := make(chan struct{})
	dbRelease := make(chan struct{})
	var hookActive atomic.Bool

	store := &hookedScheduleStore{
		flakyScheduleStore: baseStore,
		onSetting: func(key string) {
			if key != RunsKey || !hookActive.Load() {
				return
			}
			// Acquiring c.sched.Mu via LiveRound and LockedSchedule while inside DB read proves the caller does not
			// hold c.sched.Mu during DB I/O.
			if _, ok := comp.LiveRound("mac", "chat-race", now); ok {
				t.Errorf("expected ambiguous live round during multi-round test")
			}
			if sc, err := comp.LockedSchedule(context.Background()); err == nil {
				sc.Mu.Unlock()
			}
			close(dbEntered)
			<-dbRelease
		},
	}

	c, host, _ := newPagedStateHarness(t, "task-alpha", store)
	comp = c
	host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
		if hookActive.Load() {
			// Acquiring c.sched.Mu via LiveRound inside the RPC proves history reads happen outside c.sched.Mu.
			_, _ = c.LiveRound("mac", "chat-race", now)
			close(rpcEntered)
			<-rpcRelease
		}
		return rawHistoryResponse{
			Items:   []proto.Item{{ID: "u-race", Seq: 5, Role: "user", Kind: proto.KindText, Text: "recent"}},
			HasMore: boolPtr(true),
		}
	}

	// Phase 1: Prove TOCTOU safety — round ends while ToolScheduleStateSet is paused in DB read, so once it enters
	// c.sched.Mu and re-verifies with liveRoundLocked, staging is refused.
	key := c.OpenTaskStateDraftFor("task-alpha", "run_race_1")
	c.noteRunRound("mac", "chat-race", "task-alpha", "", "run_race_1", now)
	c.noteRunRound("mac", "chat-race", "task-beta", "", "run_race_2", now)
	hookActive.Store(true)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-race", stateSetArgs(key, "toctou-cursor"))
		errCh <- err
	}()

	select {
	case <-rpcEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock or timeout waiting for RPC hook")
	}
	close(rpcRelease)

	select {
	case <-dbEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock or timeout waiting for DB hook")
	}
	// Tear down the round while ToolScheduleStateSet is still outside c.sched.Mu.
	c.EndRound("mac", "chat-race", "task-alpha")
	c.EndRound("mac", "chat-race", "task-beta")
	close(dbRelease)

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("TOCTOU race: staging succeeded after round ended during DB read")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock waiting for ToolScheduleStateSet to finish")
	}
	hookActive.Store(false)

	// Phase 2: Stress concurrent ToolScheduleStateSet, LiveRound, noteRunRound, EndRound, and takeTaskStateDraft
	// under -race.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				runID := fmt.Sprintf("run_stress_%d_%d", id, i)
				k := c.OpenTaskStateDraftFor("task-alpha", runID)
				c.noteRunRound("mac", "chat-stress", "task-alpha", "", runID, now)
				_, _ = c.ToolScheduleStateSet(t.Context(), "mac", "chat-stress", stateSetArgs(k, "stress-cursor"))
				_, _ = c.LiveRound("mac", "chat-stress", now)
				c.EndRound("mac", "chat-stress", "task-alpha")
				c.takeTaskStateDraft(k)
			}
		}(g)
	}
	wg.Wait()
}

// TestWaitRunBackgroundIncompletePageDoesNotCountTowardPromptUnknownLimit verifies that incomplete pages
// (partial, fallback, or has_more) do not burn prompt_unknown_limit and allow the run to settle once the prompt
// page becomes readable.
func TestWaitRunBackgroundIncompletePageDoesNotCountTowardPromptUnknownLimit(t *testing.T) {
	now := time.Now().UTC()
	c, host, base := newPagedStateHarness(t, "patrol-alpha", nil)
	c.SetTurnPoll(5 * time.Millisecond)
	key := c.OpenTaskStateDraftFor("patrol-alpha", "run_inc_1")
	prompt := patrolPromptItem("u-prompt-inc", 1, "run_inc_1", key, now)
	answer := proto.Item{ID: "a-inc-final", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Done."}
	end := turnDurationItem()
	end.Seq = 6

	base.SetSessions("mac", proto.Session{
		MachineID: "mac",
		SessionID: "chat-inc",
		Assistant: true,
		Status:    proto.StatusDone,
		State:     proto.StateIdle,
	})

	var polls atomic.Int32
	host.historyHandler = func(_ context.Context, _, _ string, _, limit, beforeSeq int) rawHistoryResponse {
		if limit == 1 {
			return rawHistoryResponse{Items: []proto.Item{end}, HasMore: boolPtr(false)}
		}
		if beforeSeq > 0 {
			return rawHistoryResponse{Err: errors.New("temporary earlier page timeout")}
		}
		n := polls.Add(1)
		if n <= int32(taskStateUnknownLimit+2) {
			// Incomplete pages exceed taskStateUnknownLimit; they must not trigger prompt_unknown_limit.
			return rawHistoryResponse{
				Items:         []proto.Item{answer, end},
				HasMore:       boolPtr(true),
				Partial:       n%2 == 1,
				NextBeforeSeq: 5,
			}
		}
		return rawHistoryResponse{
			Items:   []proto.Item{prompt, answer, end},
			HasMore: boolPtr(false),
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	items, _, ok, why := c.waitRunBackgroundFor(&scheduledWatchWindow{ctx: ctx}, "mac", "chat-inc", key, "run_inc_1")
	if !ok || why != "answered" {
		t.Fatalf("waitRunBackgroundFor = (ok=%v, why=%q), want (true, answered) after %d polls", ok, why, polls.Load())
	}
	if len(items) == 0 || runPromptEvidenceFor(items, key, "run_inc_1") != promptStatusCurrent {
		t.Fatalf("expected settled window to contain current prompt, got %d items", len(items))
	}
}

// TestReadTaskStateHistoryWindowBoundedBackwardPagingStopsAtLimit verifies that backward paging is strictly bounded
// by taskStateMaxBackwardPages and stops immediately if an older node ignores before_seq.
func TestReadTaskStateHistoryWindowBoundedBackwardPagingStopsAtLimit(t *testing.T) {
	t.Run("stops at taskStateMaxBackwardPages", func(t *testing.T) {
		c, host, _ := newPagedStateHarness(t, "patrol-alpha", nil)
		host.historyHandler = func(_ context.Context, _, _ string, _, _, beforeSeq int) rawHistoryResponse {
			hi := 100
			if beforeSeq > 0 {
				hi = beforeSeq - 1
			}
			lo := max(hi-4, 1)
			items := []proto.Item{
				{ID: fmt.Sprintf("i-%d", lo), Seq: lo, Role: "assistant", Kind: proto.KindText, Text: "step"},
				{ID: fmt.Sprintf("i-%d", hi), Seq: hi, Role: "assistant", Kind: proto.KindText, Text: "step"},
			}
			return rawHistoryResponse{
				Items:         items,
				HasMore:       boolPtr(lo > 1),
				History:       "hist-bounded",
				NextBeforeSeq: lo,
			}
		}

		win := c.readTaskStateHistoryWindow(t.Context(), "mac", "chat-long", "missing-key", "run_missing")
		if !win.read || !win.incomplete() {
			t.Fatalf("expected incomplete bounded window, got %+v", win)
		}
		if got := host.callCount(); got != taskStateMaxBackwardPages {
			t.Fatalf("backward paging made %d RPC calls, want bounded %d", got, taskStateMaxBackwardPages)
		}
	})

	t.Run("stops when legacy node ignores before_seq", func(t *testing.T) {
		c, host, _ := newPagedStateHarness(t, "patrol-alpha", nil)
		tail := []proto.Item{
			{ID: "i-20", Seq: 20, Role: "assistant", Kind: proto.KindText, Text: "tail-1"},
			{ID: "i-21", Seq: 21, Role: "assistant", Kind: proto.KindText, Text: "tail-2"},
		}
		host.historyHandler = func(_ context.Context, _, _ string, _, _, _ int) rawHistoryResponse {
			return rawHistoryResponse{Items: slices.Clone(tail), HasMore: nil}
		}

		win := c.readTaskStateHistoryWindow(t.Context(), "mac", "chat-legacy-ignore", "missing-key", "run_missing")
		if !win.read || len(win.items) != len(tail) {
			t.Fatalf("expected non-duplicated tail (%d items), got %d items", len(tail), len(win.items))
		}
		if got := host.callCount(); got != 2 {
			t.Fatalf("expected 2 RPC calls (initial + 1 detected ignored before_seq), got %d", got)
		}
	})
}

// TestWatchScheduledRunPagedPromptCommitsRevisionPlusOneEndToEnd exercises the full end-to-end flow:
//  1. A recurring task at revision 1 dispatches run_e2e_1 whose prompt scrolls 3 pages behind the latest turns.
//  2. schedule_state_set succeeds via LiveRound binding on the incomplete tail page and stages the updated state.
//  3. WatchScheduledRun -> finishTaskStateRun -> runSucceeded page backward to locate the prompt, verify terminal
//     evidence, and commit TaskStateNote at revision+1 (revision 2).
func TestWatchScheduledRunPagedPromptCommitsRevisionPlusOneEndToEnd(t *testing.T) {
	now := time.Now().UTC()
	const sid = "chat-paged-e2e"
	task := Task{
		ID:            "patrol-alpha",
		Title:         "Synthetic Patrol",
		Prompt:        "Check synthetic cursor.",
		Repeat:        RepeatInterval,
		EveryMinutes:  30,
		Enabled:       true,
		MachineID:     "mac",
		SessionID:     sid,
		LastSessionID: sid,
		StateNote:     &TaskStateNote{Text: "cursor-v1", Revision: 1, UpdatedAt: now.Add(-time.Hour)},
	}
	c, host, base := newPagedStateHarness(t, task.ID, nil)
	c.SetTurnPoll(5 * time.Millisecond)

	runID := "run_e2e_1"
	key := c.OpenTaskStateDraftFor(task.ID, runID)
	task.StateRunKey = key
	task.promptRunID = runID
	c.sched.Tasks = []Task{task}
	run := ScheduleRun{
		ID:        runID,
		Kind:      "routine",
		RefID:     task.ID,
		Title:     task.Title,
		Due:       now,
		At:        now,
		Phase:     assistantwire.ScheduleAccepted,
		Status:    RunOK,
		MachineID: "mac",
		SessionID: sid,
	}
	c.sched.Runs = []ScheduleRun{run}
	c.noteRunRound("mac", sid, task.ID, "", runID, now)

	prompt := patrolPromptItem("u-prompt-e2e", 1, runID, key, now)
	wake1 := proto.Item{
		ID: "u-wake-1", Seq: 6, Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Subagent 1 finished.", &proto.MessageSource{Kind: proto.SourceSupervision}),
	}
	wake2 := proto.Item{
		ID: "u-wake-2", Seq: 11, Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Subagent 2 finished.", &proto.MessageSource{Kind: proto.SourceSupervision}),
	}
	midWork := proto.Item{ID: "a-mid", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "Processing part 1."}
	finalAns := proto.Item{ID: "a-final", Seq: 14, Role: "assistant", Kind: proto.KindText, Text: "All checks complete."}
	end := turnDurationItem()
	end.Seq = 15

	var finished atomic.Bool
	host.historyHandler = func(_ context.Context, _, _ string, _, limit, beforeSeq int) rawHistoryResponse {
		if limit == 1 {
			if finished.Load() {
				return rawHistoryResponse{Items: []proto.Item{end}, HasMore: boolPtr(false)}
			}
			return rawHistoryResponse{Items: []proto.Item{wake2}, HasMore: boolPtr(false)}
		}
		switch {
		case beforeSeq == 0:
			items := []proto.Item{wake2}
			if finished.Load() {
				items = append(items, finalAns, end)
			}
			return rawHistoryResponse{Items: items, HasMore: boolPtr(true), History: "hist-e2e", NextBeforeSeq: 11}
		case beforeSeq == 11:
			return rawHistoryResponse{Items: []proto.Item{wake1, midWork}, HasMore: boolPtr(true), History: "hist-e2e", NextBeforeSeq: 6}
		case beforeSeq == 6:
			return rawHistoryResponse{Items: []proto.Item{prompt}, HasMore: boolPtr(false), History: "hist-e2e", NextBeforeSeq: 1}
		default:
			return rawHistoryResponse{Items: nil, HasMore: boolPtr(false), History: "hist-e2e"}
		}
	}
	// LastTurnItems returns only the final page without the prompt (just like turns=1 on a real node).
	host.lastTurnOverride = func(_ context.Context, _, _ string) ([]proto.Item, bool) {
		if finished.Load() {
			return []proto.Item{wake2, finalAns, end}, true
		}
		return []proto.Item{wake2}, true
	}

	base.SetSessions("mac", proto.Session{
		MachineID: "mac", SessionID: sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking,
	})
	workingSeen := make(chan struct{}, 1)
	host.onSession = func(sess proto.Session) {
		if sess.Status == proto.StatusWorking {
			select {
			case workingSeen <- struct{}{}:
			default:
			}
		}
	}

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
	}()

	select {
	case <-workingSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never observed the working session")
	}

	// Stage updated state while the prompt is 3 pages behind the tail (incomplete page 0 has no prompt).
	res, err := c.ToolScheduleStateSet(t.Context(), "mac", sid, stateSetArgs(key, "cursor-v2"))
	if err != nil || !strings.Contains(res, "not yet saved") {
		t.Fatalf("schedule_state_set via live-round binding failed: (%q, %v)", res, err)
	}

	// Complete the turn so WatchScheduledRun pages back, verifies, and commits revision+1.
	finished.Store(true)
	base.SetSessions("mac", proto.Session{
		MachineID: "mac", SessionID: sid, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, Rev: 2, UpdatedAt: now.Add(time.Second),
	})

	select {
	case <-watched:
	case <-time.After(5 * time.Second):
		t.Fatalf("WatchScheduledRun did not complete after paged prompt finished; logs:\n%s", host.logText())
	}

	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	settledRun := c.sched.Runs[0]
	_, draftStillOpen := c.sched.StateDrafts[key]
	c.sched.Mu.Unlock()

	if saved == nil || saved.Text != "cursor-v2" || saved.Revision != 2 {
		t.Fatalf("saved StateNote = %+v, want Text=cursor-v2 Revision=2 (revision+1)", saved)
	}
	if settledRun.Status != RunOK || settledRun.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("settled run = (status=%q, phase=%q), want (ok, succeeded)", settledRun.Status, settledRun.Phase)
	}
	if draftStillOpen {
		t.Fatal("committed state draft was not cleaned up")
	}
}

// TestWatchScheduledRunLocatesPromptByScheduleRunIDAndCommitsRevisionPlusOne verifies that watcher backward paging
// can also locate the current run's prompt by Source.ScheduleRunID and commit revision+1.
func TestWatchScheduledRunLocatesPromptByScheduleRunIDAndCommitsRevisionPlusOne(t *testing.T) {
	now := time.Now().UTC()
	const sid = "chat-runid-e2e"
	task := Task{
		ID:            "patrol-alpha",
		Title:         "Synthetic Patrol",
		Prompt:        "Check synthetic cursor.",
		Repeat:        RepeatInterval,
		EveryMinutes:  30,
		Enabled:       true,
		MachineID:     "mac",
		SessionID:     sid,
		LastSessionID: sid,
		StateNote:     &TaskStateNote{Text: "cursor-v3", Revision: 3, UpdatedAt: now.Add(-time.Hour)},
	}
	c, host, base := newPagedStateHarness(t, task.ID, nil)
	c.SetTurnPoll(5 * time.Millisecond)

	runID := "run_src_id_4"
	key := c.OpenTaskStateDraftFor(task.ID, runID)
	task.StateRunKey = key
	task.promptRunID = runID
	c.sched.Tasks = []Task{task}
	run := ScheduleRun{
		ID:        runID,
		Kind:      "routine",
		RefID:     task.ID,
		Title:     task.Title,
		Due:       now,
		At:        now,
		Phase:     assistantwire.ScheduleAccepted,
		Status:    RunOK,
		MachineID: "mac",
		SessionID: sid,
	}
	c.sched.Runs = []ScheduleRun{run}
	c.noteRunRound("mac", sid, task.ID, "", runID, now)

	// Earlier page holds a patrol prompt identified by Source.ScheduleRunID without inline key text.
	promptByRunID := patrolPromptItem("u-prompt-runid", 1, runID, "", now)
	wake := proto.Item{
		ID: "u-wake-runid", Seq: 8, Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Background job done.", &proto.MessageSource{Kind: proto.SourceSupervision}),
	}
	finalAns := proto.Item{ID: "a-runid-final", Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "Summary delivered."}
	end := turnDurationItem()
	end.Seq = 10

	var finished atomic.Bool
	host.historyHandler = func(_ context.Context, _, _ string, _, limit, beforeSeq int) rawHistoryResponse {
		if limit == 1 {
			if finished.Load() {
				return rawHistoryResponse{Items: []proto.Item{end}, HasMore: boolPtr(false)}
			}
			return rawHistoryResponse{Items: []proto.Item{wake}, HasMore: boolPtr(false)}
		}
		if beforeSeq == 0 {
			items := []proto.Item{wake}
			if finished.Load() {
				items = append(items, finalAns, end)
			}
			return rawHistoryResponse{Items: items, HasMore: boolPtr(true), History: "hist-runid", NextBeforeSeq: 8}
		}
		return rawHistoryResponse{Items: []proto.Item{promptByRunID}, HasMore: boolPtr(false), History: "hist-runid", NextBeforeSeq: 1}
	}
	host.lastTurnOverride = func(_ context.Context, _, _ string) ([]proto.Item, bool) {
		if finished.Load() {
			return []proto.Item{wake, finalAns, end}, true
		}
		return []proto.Item{wake}, true
	}

	base.SetSessions("mac", proto.Session{
		MachineID: "mac", SessionID: sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking,
	})
	workingSeen := make(chan struct{}, 1)
	host.onSession = func(sess proto.Session) {
		if sess.Status == proto.StatusWorking {
			select {
			case workingSeen <- struct{}{}:
			default:
			}
		}
	}

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
	}()

	select {
	case <-workingSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never observed the working session")
	}

	if _, err := c.ToolScheduleStateSet(t.Context(), "mac", sid, stateSetArgs(key, "cursor-v4")); err != nil {
		t.Fatalf("schedule_state_set failed: %v", err)
	}

	finished.Store(true)
	base.SetSessions("mac", proto.Session{
		MachineID: "mac", SessionID: sid, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, Rev: 2, UpdatedAt: now.Add(time.Second),
	})

	select {
	case <-watched:
	case <-time.After(5 * time.Second):
		t.Fatalf("WatchScheduledRun did not complete via Source.ScheduleRunID paging; logs:\n%s", host.logText())
	}

	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	c.sched.Mu.Unlock()
	if saved == nil || saved.Text != "cursor-v4" || saved.Revision != 4 {
		t.Fatalf("saved StateNote = %+v, want Text=cursor-v4 Revision=4 (revision+1)", saved)
	}
}
