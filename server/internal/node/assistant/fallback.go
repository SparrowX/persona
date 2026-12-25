// Wave 12-2 fallback-hold core: the conversation-scoped model stickiness that
// keeps a fallback that answered on the same model for a bounded window. The
// node package owns the conversation maps and locks; this package holds the
// classification and execution projection behind the narrow HoldDeps port.
package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// HoldDuration is how long messages asking for the model a recovery moved
// away from stay on its fallback. A compaction ends it sooner, as does any
// other model picked.
const HoldDuration = assistantrecovery.HoldDuration

// RefusalSticky is how soon after a fallback answered a repeated refusal skips
// the same-model retry and advances to the next model.
const RefusalSticky = assistantrecovery.RefusalSticky

// HoldRecord is the node-owned fallback record projected across the port. It
// has no exported fields: the node constructs it and reads it through the
// accessors, keeping the rich node execution type on the node side.
type HoldRecord struct {
	launcher string
	from     modelswitch.Execution
	to       modelswitch.Execution
	at       time.Time
	until    time.Time
}

// NewHoldRecord builds a hold projection.
func NewHoldRecord(launcher string, from, to modelswitch.Execution, at, until time.Time) HoldRecord {
	return HoldRecord{launcher: launcher, from: from, to: to, at: at, until: until}
}

func (h HoldRecord) Launcher() string            { return h.launcher }
func (h HoldRecord) From() modelswitch.Execution { return h.from }
func (h HoldRecord) To() modelswitch.Execution   { return h.to }
func (h HoldRecord) At() time.Time               { return h.at }
func (h HoldRecord) Until() time.Time            { return h.until }
func (h HoldRecord) WithUntil(until time.Time) HoldRecord {
	h.until = until
	return h
}

// HoldDeps is the node state the hold core reads and mutates. Every method is
// implemented by the node root's fallback adapter; no node type crosses.
type HoldDeps interface {
	Lock()
	Unlock()
	Hold(id string) (HoldRecord, bool)
	PutHold(id string, rec HoldRecord)
	DeleteHold(id string)
	RecoveryMark(id string) *proto.ModelRecovery
	// ColdState returns the persisted session identity together with its
	// ModelRecovery marker, from one state snapshot, for cold-restart
	// reconstruction when the live recovery map is empty.
	ColdState(id string) (launcher, model, effort, fingerprint string, marker *proto.ModelRecovery, ok bool)
	ClearModelRecovery(id string)
	Unavailable() map[string]time.Time
	OneMillionSuffix() string
}

// Choice projects an execution identity onto the node-free policy value.
func Choice(e modelswitch.Execution) assistantrecovery.Choice {
	return assistantrecovery.NewChoice(e.Model, e.Effort, e.UseEffort, e.Fingerprint)
}

// SameChoice reports whether two requests ask for the same model identity.
func SameChoice(a, b modelswitch.Execution) bool {
	return assistantrecovery.SameChoice(Choice(a), Choice(b))
}

// HeldExecution is the execution conversation id's message runs on, whether a
// pre-existing hold expired naturally, and whether the selected execution is
// the stored fallback "to" record (the node then merges the result onto that
// record to preserve node-only execution fields). The node root copies the
// returned execution back onto its modelExecution.
//
// projectHeld, when non-nil, runs while the hold lock is held and the selected
// execution is a stored fallback record. The node uses it to copy fields that
// exist only on its own fallback record inside the critical section, so it
// never reads its map after the lock is released.
func HeldExecution(d HoldDeps, id, launcher string, asked modelswitch.Execution, projectHeld func()) (exec modelswitch.Execution, expired, heldRecord bool) {
	d.Lock()
	defer d.Unlock()
	asked.NewModelChoice = false
	h, ok := d.Hold(id)
	now := time.Now()
	if ok {
		dec := assistantrecovery.ClassifyHold(
			assistantrecovery.NewHold(h.Launcher(), Choice(h.From()), h.At(), h.Until()),
			launcher, Choice(asked), now)
		switch {
		case dec.DeleteHold():
			d.DeleteHold(id)
			return asked, true, false // age does not turn this exact old request into a cold restart
		case dec.Aged():
			asked.NewModelChoice = true
			return asked, false, false
		case dec.NaturalExpiry() || dec.NewChoice():
			expired = dec.NaturalExpiry()
			asked.NewModelChoice = dec.NewChoice()
			return asked, expired, false
		default:
			out := h.To()
			// The hold selects a fallback model, never the fallback turn's authorization. Keep this message's fresh origin
			// decision so an ordinary-to-Inbox change still selects a new built-in tool policy before any input is written.
			out.Origin, out.OriginKnown = asked.Origin, asked.OriginKnown
			out.IsMain, out.Public, out.Interject, out.Ultracode = asked.IsMain, asked.Public, asked.Interject, asked.Ultracode // the message's own
			out.SupervisionInstructions = asked.SupervisionInstructions
			out.SupervisionRole = asked.SupervisionRole
			out.StyleInstructions = asked.StyleInstructions
			out.NewModelChoice = false // the old hold selected this execution, not a new pick
			out.PersistedModel = false
			out.FromRecovery = true
			if projectHeld != nil {
				projectHeld()
			}
			return out, false, true
		}
	}

	// A cold restart can leave only the persisted marker. Its own original execution identity is authoritative:
	// recovery sends may have overwritten the session's current model and effort. The live map takes precedence;
	// when it is empty the marker from the same persisted state snapshot is the fallback. ColdState's launcher is
	// the persisted session launcher; launcher is the request's actual launcher and must stay distinct, so a
	// launcher change is compared against the state the recovery originally ran on.
	r := d.RecoveryMark(id)
	stateLauncher, model, effort, fingerprint, persisted, haveState := d.ColdState(id)
	if r == nil {
		r = persisted
	}
	st := assistantrecovery.NewColdState(stateLauncher, model, effort, fingerprint, haveState)
	if !assistantrecovery.Switched(r) {
		return asked, false, false
	}
	_, _, asked.NewModelChoice = assistantrecovery.ReconstructCold(r, Choice(asked), launcher, st)
	return asked, false, false
}

// CommitChoice ends the old recovery chain after the new choice's input was
// actually delivered. A rejected preflight or an active process that retains
// its old execution never reaches this commit.
func CommitChoice(d HoldDeps, id string, e modelswitch.Execution) {
	if !e.NewModelChoice {
		return
	}
	d.Lock()
	if h, ok := d.Hold(id); ok {
		if time.Since(h.At()) >= RefusalSticky {
			d.DeleteHold(id)
		} else {
			d.PutHold(id, h.WithUntil(time.Time{})) // the hold is over; the sticky record keeps the old chain's retry budget
		}
	}
	d.Unlock()
	d.ClearModelRecovery(id)
}

// IsUnavailable reports whether model was recently found unavailable on
// launcher and has not expired.
func IsUnavailable(d HoldDeps, launcher, model string) bool {
	if launcher == "" || model == "" {
		return false
	}
	d.Lock()
	defer d.Unlock()
	available, expired := assistantrecovery.UnavailableLookup(d.Unavailable(), launcher, model, d.OneMillionSuffix(), time.Now())
	for _, k := range expired {
		delete(d.Unavailable(), k)
	}
	return available
}

// MarkUnavailableUsed marks every non-expired unavailable model of launcher as
// used by chain r. The node lock is held by the caller.
func MarkUnavailableUsed(d HoldDeps, launcher string, used map[string]bool) {
	now := time.Now()
	for _, k := range assistantrecovery.ExpiredUnavailableKeys(d.Unavailable(), now) {
		delete(d.Unavailable(), k)
	}
	for m := range assistantrecovery.LauncherUnavailableModels(d.Unavailable(), launcher, now) {
		used[m] = true
	}
}
