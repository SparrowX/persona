package agy

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// WorkTurn tracks the node's own driving work through the Antigravity companion
// for one conversation so that, where no kernel lock table can be read, the
// companion's own turns and settling transcript exports are not mistaken for an
// external terminal agy writing the transcript. The node kernel owns the map and
// its registry lock; this type is the lock-free transition logic.
type WorkTurn = workTurnEntry

type workTurnEntry struct {
	InFlight    int
	Active      bool
	SawWorking  bool // the companion pushed StatusWorking/StatusBlocked for this turn
	Cancelled   bool // an async stop is acknowledged and the companion is still unwinding
	OwnerSerial int  // runtimeConn.serial that owns the turn
	Seq         uint64
	EndedAt     time.Time
}

// MethodWritesTranscript reports whether an RPC method makes the companion write
// the conversation transcript. session.close does not write but still tracks a
// turn so a close can reset state.
func MethodWritesTranscript(method string) bool {
	switch method {
	case "session.send", proto.MethodSessionSendUnseen, "session.queue.send_now",
		"session.interrupt", "session.fork", "session.rewind":
		return true
	}
	return false
}

// BeginCall advances the call sequence and counts a transcript-writing call as
// in flight. It returns the sequence token the finish callback must present.
func (t *workTurnEntry) BeginCall(method string) uint64 {
	t.Seq++
	callSeq := t.Seq
	if MethodWritesTranscript(method) {
		t.InFlight++
	}
	return callSeq
}

// Finish applies the settled outcome of one driving call. sessionWorking is the
// kernel's current sessions-list verdict for the conversation; ownerSerial is
// the connection serial the call started on.
func (t *workTurnEntry) Finish(method string, callSeq uint64, callErr error, settled bool, ownerSerial int, sessionWorking bool, now time.Time) {
	if MethodWritesTranscript(method) && t.InFlight > 0 {
		t.InFlight--
	}
	if callErr != nil {
		return
	}
	switch method {
	case "session.send", proto.MethodSessionSendUnseen, "session.queue.send_now":
		// Preserve sawWorking if the turn was already confirmed working on this connection, or if the
		// companion already pushed StatusWorking/StatusBlocked while session.send was in flight.
		wasWorking := t.Active && t.SawWorking && t.OwnerSerial == ownerSerial
		t.Active = true
		t.OwnerSerial = ownerSerial
		t.SawWorking, t.Cancelled = wasWorking || sessionWorking, false
		t.EndedAt = now
	case "session.interrupt":
		t.EndedAt = now
		t.Cancelled = callSeq != t.Seq && t.Cancelled || callSeq == t.Seq && !settled
		// Only clear active when the companion confirmed the turn settled and no newer call superseded it.
		if settled && callSeq == t.Seq {
			t.Active = false
			t.SawWorking = false
		}
	case "session.close":
		if callSeq == t.Seq {
			t.Active, t.SawWorking, t.Cancelled = false, false, false
		}
	default: // session.fork, session.rewind
		t.EndedAt = now
	}
}

// MarkDelta records live streaming output as evidence the turn is alive.
func (t *workTurnEntry) MarkDelta(now time.Time) { t.EndedAt = now }

// Observe applies one runtime.sessions list status for the turn's conversation.
// listed reports whether the conversation appeared in the list; status is the
// raw session status (empty when not listed). settleWindow is the export settle
// grace period.
func (t *workTurnEntry) Observe(status string, listed bool, now time.Time, settleWindow time.Duration) {
	activeStatus := listed && (status == proto.StatusWorking || status == proto.StatusBlocked)
	// Expire an unconfirmed fast turn before inspecting StatusWorking so it can never later latch onto an external
	// terminal agy's working status. An acknowledged cancel that still reports working is not expired, though.
	if !t.SawWorking && t.InFlight == 0 && now.Sub(t.EndedAt) > settleWindow && !(t.Cancelled && activeStatus) {
		t.Active, t.Cancelled = false, false
		return
	}
	if activeStatus {
		t.SawWorking = true
		t.EndedAt = now
		return
	}
	// An acknowledged cancel ends on the first non-working status the companion pushes, even when StatusWorking
	// was never seen and the export settle window has not passed.
	cancelEnds := t.Cancelled && !activeStatus
	if t.SawWorking || cancelEnds || !listed {
		t.Active, t.SawWorking, t.Cancelled = false, false, false
		t.EndedAt = now
	}
}

// DisconnectOwner clears an active turn owned by a disconnecting companion
// connection.
func (t *workTurnEntry) DisconnectOwner(ownerSerial int, now time.Time) {
	if t.Active && t.OwnerSerial == ownerSerial {
		t.Active, t.SawWorking, t.Cancelled = false, false, false
		t.EndedAt = now
	}
}

// OwnsWrite reports whether a transcript write at writtenAt is attributable to
// the companion's own active turn or its settling export window.
func (t *workTurnEntry) OwnsWrite(writtenAt, now time.Time, settleWindow time.Duration) bool {
	if t.InFlight > 0 {
		return true
	}
	if t.Active {
		if t.SawWorking || now.Sub(t.EndedAt) <= settleWindow {
			return true
		}
		t.Active, t.Cancelled = false, false
	}
	return !t.EndedAt.IsZero() && !writtenAt.After(t.EndedAt.Add(settleWindow))
}

// IsActive reports whether the node currently has an in-flight or unsettled
// companion driving call owned by ownerSerial.
func (t *workTurnEntry) IsActive(ownerSerial int, now time.Time, settleWindow time.Duration) bool {
	if t.InFlight > 0 {
		return true
	}
	if !t.Active || t.OwnerSerial != ownerSerial {
		return false
	}
	if t.SawWorking {
		return true
	}
	if now.Sub(t.EndedAt) <= settleWindow {
		return true
	}
	t.Active, t.Cancelled = false, false
	return false
}

// PruneWork drops turns that are finished and past the retention cutoff once the
// map exceeds maxEntries. It also expires stale unconfirmed active turns. The
// caller holds the registry lock.
func PruneWork(work map[string]*WorkTurn, now time.Time, activeWindow, settleWindow time.Duration, maxEntries int) {
	if len(work) <= maxEntries {
		return
	}
	cutoff := activeWindow + settleWindow
	for conv, e := range work {
		if e.Active && !e.SawWorking && e.InFlight == 0 && now.Sub(e.EndedAt) > settleWindow {
			e.Active, e.Cancelled = false, false
		}
		if e.InFlight == 0 && !e.Active && (e.EndedAt.IsZero() || now.Sub(e.EndedAt) > cutoff) {
			delete(work, conv)
		}
	}
}
