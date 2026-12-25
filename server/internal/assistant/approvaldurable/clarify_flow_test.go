package approvaldurable

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// clarifyTestPort is a minimal in-memory ClarifyPort for exercising ClarifyFlow
// concurrency, generation guards, and lock-scope invariants without a Service.
type clarifyTestPort struct {
	platform.Base

	mu       sync.Mutex
	cards    map[string]*drQuarantineCard
	working  map[string]bool
	t        *testing.T
	waitWin  time.Duration
	initWin  time.Duration
	pauseWin time.Duration

	scheduledFn      func(ctx context.Context, machine, session string) bool
	startJournalFn   func(ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error
	updateDeadlineFn func(ctx context.Context, id string, createdAt, deadline time.Time) error
	journalStartedFn func(ctx context.Context, ix proto.Interaction) error
	journalAbortedFn func(ctx context.Context, ix proto.Interaction)
	prepareSendFn    func(ctx context.Context, ix proto.Interaction, text, clientMsgID, cardID string, origin *ClarificationOrigin) (ClarifySend, error)
	showCardFn       func(ix proto.Interaction)
	endIfFn          func(card ClarifyCard, status, reason, text string, guard func(*Prepared) bool) bool
}

type clarifyTestTx struct {
	p *clarifyTestPort
}

// assertUnlocked verifies that the calling goroutine does not hold p.mu.
// Because sync.Mutex is non-reentrant, acquiring and releasing it here would
// deadlock immediately if any IO/notification callback ran inside WithFleet.
func (p *clarifyTestPort) assertUnlocked(string) {
	p.mu.Lock()
	p.mu.Unlock()
}

func (p *clarifyTestPort) WithFleet(fn func(FleetTx)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(clarifyTestTx{p: p})
}

func (tx clarifyTestTx) CardByID(id string) ClarifyCard {
	c := tx.p.cards[id]
	if c == nil {
		return nil
	}
	return c
}

func (tx clarifyTestTx) CardCurrent(card ClarifyCard) bool {
	c, ok := card.(*drQuarantineCard)
	return ok && tx.p.cards[c.ix.ID] == c
}

func (tx clarifyTestTx) PrevWorking(machine, session string) bool {
	return tx.p.working[machine+"/"+session]
}

func (tx clarifyTestTx) SessionCards(session string, visit func(ClarifyCard)) {
	for _, c := range tx.p.cards {
		if c.prepared != nil && c.ix.SessionID == session {
			visit(c)
		}
	}
}

func (tx clarifyTestTx) TurnCards(machine, session string, visit func(ClarifyCard)) {
	for _, c := range tx.p.cards {
		if c.prepared != nil && c.ix.MachineID == machine && c.ix.SessionID == session {
			visit(c)
		}
	}
}

func (tx clarifyTestTx) Orphan(ClarifyCard) bool                         { return false }
func (tx clarifyTestTx) ArmStaleTimer(ClarifyCard)                       {}
func (tx clarifyTestTx) InstallRecoveredPrepared(ClarifyCard, *Prepared) {}

func (p *clarifyTestPort) WaitingWindow() time.Duration {
	if p.waitWin > 0 {
		return p.waitWin
	}
	return time.Hour
}

func (p *clarifyTestPort) InitialWait() time.Duration {
	if p.initWin > 0 {
		return p.initWin
	}
	return time.Minute
}

func (p *clarifyTestPort) PauseBudget() time.Duration {
	if p.pauseWin > 0 {
		return p.pauseWin
	}
	return 24 * time.Hour
}

func (p *clarifyTestPort) PersistentOwnerProposal(proto.Interaction) bool { return false }

func (p *clarifyTestPort) DispatchConversationScheduled(ctx context.Context, machine, session string) bool {
	p.assertUnlocked("DispatchConversationScheduled")
	if p.scheduledFn != nil {
		return p.scheduledFn(ctx, machine, session)
	}
	return false
}

func (p *clarifyTestPort) StartApprovalJournal(ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error {
	p.assertUnlocked("StartApprovalJournal")
	if p.startJournalFn != nil {
		return p.startJournalFn(ctx, ix, waitingUntil)
	}
	return nil
}

func (p *clarifyTestPort) UpdateInteractionDeadline(ctx context.Context, id string, createdAt, deadline time.Time) error {
	p.assertUnlocked("UpdateInteractionDeadline")
	if p.updateDeadlineFn != nil {
		return p.updateDeadlineFn(ctx, id, createdAt, deadline)
	}
	return nil
}

func (p *clarifyTestPort) UpdatePreparedExpiry(context.Context, ClarifyCard, time.Time) error {
	p.assertUnlocked("UpdatePreparedExpiry")
	return nil
}

func (p *clarifyTestPort) JournalAborted(ctx context.Context, ix proto.Interaction) {
	p.assertUnlocked("JournalAborted")
	if p.journalAbortedFn != nil {
		p.journalAbortedFn(ctx, ix)
	}
}

func (p *clarifyTestPort) JournalStarted(ctx context.Context, ix proto.Interaction) error {
	p.assertUnlocked("JournalStarted")
	if p.journalStartedFn != nil {
		return p.journalStartedFn(ctx, ix)
	}
	return nil
}

func (p *clarifyTestPort) PrepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, cardID string, origin *ClarificationOrigin) (ClarifySend, error) {
	p.assertUnlocked("PrepareClarifySend")
	if p.prepareSendFn != nil {
		return p.prepareSendFn(ctx, ix, text, clientMsgID, cardID, origin)
	}
	return &clarifyTestSend{p: p}, nil
}

func (p *clarifyTestPort) UserSpoke(context.Context, string, string) { p.assertUnlocked("UserSpoke") }
func (p *clarifyTestPort) JustMeSent(string, string)                 { p.assertUnlocked("JustMeSent") }
func (p *clarifyTestPort) SameMachine(a, b string) bool              { return a == b }
func (p *clarifyTestPort) RandomHex(int) string                      { return "abcdef" }
func (p *clarifyTestPort) RelayInDoubt(error) bool                   { return false }

func (p *clarifyTestPort) EndPreparedIf(card ClarifyCard, status, reason, text string, guard func(*Prepared) bool) bool {
	p.assertUnlocked("EndPreparedIf")
	if p.endIfFn != nil {
		return p.endIfFn(card, status, reason, text, guard)
	}
	return false
}

func (p *clarifyTestPort) ShowCard(ix proto.Interaction) {
	p.assertUnlocked("ShowCard")
	if p.showCardFn != nil {
		p.showCardFn(ix)
	}
}

func (p *clarifyTestPort) ArmPendingReminder(proto.Interaction) {
	p.assertUnlocked("ArmPendingReminder")
}

type clarifyTestSend struct {
	p        *clarifyTestPort
	runID    string
	sendFn   func(context.Context) error
	startRun func()
}

func (s *clarifyTestSend) Send(ctx context.Context) error {
	s.p.assertUnlocked("ClarifySend.Send")
	if s.sendFn != nil {
		return s.sendFn(ctx)
	}
	return nil
}

func (s *clarifyTestSend) StartRun() {
	s.p.assertUnlocked("ClarifySend.StartRun")
	if s.startRun != nil {
		s.startRun()
	}
}

func (s *clarifyTestSend) RunID() string { return s.runID }

func newClarifyTestCard(id string, caller context.Context, detachable bool) *drQuarantineCard {
	now := time.Now().UTC()
	return &drQuarantineCard{
		ix: proto.Interaction{
			ID:         id,
			Kind:       proto.IxPermission,
			MachineID:  "m1",
			SessionID:  "s1",
			CanClarify: true,
			Detachable: detachable,
			Resumable:  detachable,
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		},
		prepared: &Prepared{
			Caller:           caller,
			Release:          make(chan struct{}),
			Deliveries:       map[string]ClarifyDelivery{},
			DecisionDeadline: now.Add(10 * time.Minute),
			DecisionGen:      1,
		},
		done:     make(chan proto.Resolution, 1),
		resolved: make(chan struct{}),
	}
}

func TestClarifyAtConcurrentDedupeConflictAndSerialization(t *testing.T) {
	card := newClarifyTestCard("ix-clarify-race", t.Context(), false)
	sendEntered := make(chan struct{})
	releaseSend := make(chan struct{})
	var sendCount atomic.Int32

	var port *clarifyTestPort
	port = &clarifyTestPort{
		Base:  platformtest.NewBase(t),
		t:     t,
		cards: map[string]*drQuarantineCard{card.ix.ID: card},
		prepareSendFn: func(_ context.Context, _ proto.Interaction, _, _, _ string, _ *ClarificationOrigin) (ClarifySend, error) {
			return &clarifyTestSend{
				p: port,
				sendFn: func(context.Context) error {
					if sendCount.Add(1) == 1 {
						close(sendEntered)
						<-releaseSend
					}
					return nil
				},
			}, nil
		},
	}

	var cf ClarifyFlow
	err1 := make(chan error, 1)
	go func() {
		err1 <- cf.ClarifyAt(port, t.Context(), card.ix.ID, "Why this file?", "msg-1", nil, nil)
	}()
	<-sendEntered

	// Same clientMsgID + same text waits on running.Done and reuses the first outcome.
	errDup := make(chan error, 1)
	go func() {
		errDup <- cf.ClarifyAt(port, t.Context(), card.ix.ID, "Why this file?", "msg-1", nil, nil)
	}()

	// Same clientMsgID + different text waits on running.Done and reports a conflict.
	errConflict := make(chan error, 1)
	go func() {
		errConflict <- cf.ClarifyAt(port, t.Context(), card.ix.ID, "Different question?", "msg-1", nil, nil)
	}()

	// Different clientMsgID serializes behind the first attempt and sends second.
	errSecond := make(chan error, 1)
	go func() {
		errSecond <- cf.ClarifyAt(port, t.Context(), card.ix.ID, "Follow up?", "msg-2", nil, nil)
	}()

	close(releaseSend)

	if err := <-err1; err != nil {
		t.Fatalf("first ClarifyAt failed: %v", err)
	}
	if err := <-errDup; err != nil {
		t.Fatalf("duplicate ClarifyAt failed: %v", err)
	}
	if err := <-errConflict; err == nil || !strings.Contains(err.Error(), "different question") {
		t.Fatalf("conflicting ClarifyAt err = %v, want different question error", err)
	}
	if err := <-errSecond; err != nil {
		t.Fatalf("second ClarifyAt failed: %v", err)
	}
	if got := sendCount.Load(); got != 2 {
		t.Fatalf("send count = %d, want 2 (first + second, dedupe/conflict must not send)", got)
	}
	t.Cleanup(func() {
		port.WithFleet(func(FleetTx) { card.prepared.StopTimersLocked() })
	})
}

func TestDetachPreparedGenRespectsGenerationScheduledAndAbortOrdering(t *testing.T) {
	t.Run("scheduled conversation never detaches", func(t *testing.T) {
		card := newClarifyTestCard("ix-sched", t.Context(), true)
		var journalCalled atomic.Bool
		port := &clarifyTestPort{
			Base:  platformtest.NewBase(t),
			t:     t,
			cards: map[string]*drQuarantineCard{card.ix.ID: card},
			scheduledFn: func(context.Context, string, string) bool {
				return true
			},
			startJournalFn: func(context.Context, proto.Interaction, time.Time) error {
				journalCalled.Store(true)
				return nil
			},
		}
		var cf ClarifyFlow
		if cf.DetachPreparedGen(port, card, 1, true) {
			t.Fatal("scheduled conversation must not detach")
		}
		if journalCalled.Load() {
			t.Fatal("scheduled conversation must not start approval journal")
		}
	})

	t.Run("stale generation is ignored", func(t *testing.T) {
		card := newClarifyTestCard("ix-stale-gen", t.Context(), true)
		var endCalled atomic.Bool
		port := &clarifyTestPort{
			Base:  platformtest.NewBase(t),
			t:     t,
			cards: map[string]*drQuarantineCard{card.ix.ID: card},
			endIfFn: func(ClarifyCard, string, string, string, func(*Prepared) bool) bool {
				endCalled.Store(true)
				return true
			},
		}
		var cf ClarifyFlow
		cf.ExpirePreparedGen(port, card, 99)
		if endCalled.Load() || card.prepared.Waiting {
			t.Fatal("stale generation must not detach or expire card")
		}
	})

	t.Run("caller cancellation holds attempt across JournalAborted", func(t *testing.T) {
		callerCtx, cancelCaller := context.WithCancel(t.Context())
		card := newClarifyTestCard("ix-abort-hold", callerCtx, true)
		abortEntered := make(chan struct{})
		releaseAbort := make(chan struct{})
		var attemptHeldDuringAbort atomic.Bool

		var port *clarifyTestPort
		port = &clarifyTestPort{
			Base:  platformtest.NewBase(t),
			t:     t,
			cards: map[string]*drQuarantineCard{card.ix.ID: card},
			startJournalFn: func(context.Context, proto.Interaction, time.Time) error {
				cancelCaller()
				return nil
			},
			journalAbortedFn: func(context.Context, proto.Interaction) {
				port.WithFleet(func(FleetTx) {
					attemptHeldDuringAbort.Store(card.prepared.Attempt != nil)
				})
				close(abortEntered)
				<-releaseAbort
			},
		}
		done := make(chan bool, 1)
		go func() {
			done <- (ClarifyFlow{}).DetachPreparedGen(port, card, 1, true)
		}()
		<-abortEntered
		if !attemptHeldDuringAbort.Load() {
			t.Fatal("a.Attempt must remain held during JournalAborted rollback")
		}
		close(releaseAbort)
		if detached := <-done; detached {
			t.Fatal("cancelled caller must not commit detach")
		}
		port.WithFleet(func(FleetTx) {
			if card.prepared.Attempt != nil {
				t.Fatal("a.Attempt was not cleared after JournalAborted")
			}
		})
	})
}

func TestPauseResumeAndChannelEndedUnderWithFleet(t *testing.T) {
	card := newClarifyTestCard("ix-pause-resume", t.Context(), false)
	var shown atomic.Int32
	var port *clarifyTestPort
	port = &clarifyTestPort{
		Base:  platformtest.NewBase(t),
		t:     t,
		cards: map[string]*drQuarantineCard{card.ix.ID: card},
		prepareSendFn: func(context.Context, proto.Interaction, string, string, string, *ClarificationOrigin) (ClarifySend, error) {
			return &clarifyTestSend{p: port, runID: "run-1"}, nil
		},
		showCardFn: func(proto.Interaction) {
			shown.Add(1)
		},
	}
	t.Cleanup(func() {
		port.WithFleet(func(FleetTx) { card.prepared.StopTimersLocked() })
	})

	var cf ClarifyFlow
	if err := cf.ClarifyAt(port, t.Context(), card.ix.ID, "Explain please?", "q-1", nil, nil); err != nil {
		t.Fatalf("ClarifyAt failed: %v", err)
	}
	if _, ok := cf.NudgeDeadline(port, card.ix); ok {
		t.Fatal("paused card must not expose an active nudge deadline")
	}

	cf.TurnStarted(port, "m1", "s1")
	if tells := cf.TurnEndedSync(port, "m1", "s1"); len(tells) != 0 {
		t.Fatalf("card resumed while channel run-1 was still active: tells=%d", len(tells))
	}
	if _, ok := cf.NudgeDeadline(port, card.ix); ok {
		t.Fatal("card must remain paused until channel run finishes")
	}

	cf.ChannelEnded(port, card.ix.ID, "run-1")
	if _, ok := cf.NudgeDeadline(port, card.ix); !ok {
		t.Fatal("card must resume once turn and channel run both finish")
	}
	if got := shown.Load(); got < 2 {
		t.Fatalf("ShowCard calls = %d, want >= 2 (pause + resume)", got)
	}
}

func TestClarifyAtElapsedDetachedWaitTriggersExpiry(t *testing.T) {
	card := newClarifyTestCard("ix-elapsed", t.Context(), true)
	past := time.Now().UTC().Add(-time.Second)
	card.prepared.Clarified = true
	card.prepared.Waiting = true
	card.prepared.DecisionDeadline = past

	var expiredCalled atomic.Bool
	port := &clarifyTestPort{
		Base:  platformtest.NewBase(t),
		t:     t,
		cards: map[string]*drQuarantineCard{card.ix.ID: card},
		endIfFn: func(_ ClarifyCard, status, _, _ string, guard func(*Prepared) bool) bool {
			if status == "expired" && guard(card.prepared) {
				expiredCalled.Store(true)
				return true
			}
			return false
		},
	}

	err := (ClarifyFlow{}).ClarifyAt(port, t.Context(), card.ix.ID, "Too late?", "late-1", nil, nil)
	if !errors.Is(err, ErrClarifyUnavailable) {
		t.Fatalf("elapsed ClarifyAt err = %v, want ErrClarifyUnavailable", err)
	}
	if !expiredCalled.Load() {
		t.Fatal("elapsed ClarifyAt did not trigger ExpirePreparedGen -> EndPreparedIf(expired)")
	}
}
