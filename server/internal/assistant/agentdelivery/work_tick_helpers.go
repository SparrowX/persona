package agentdelivery

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// LimitStillDue re-checks a usage-limit continuation immediately before sending: drops the wake
// if the CLI now resumes itself, or postpones it when the reset time moved later.
func LimitStillDue(
	e *db.SessionWork,
	c proto.Session,
	now time.Time,
	lang i18n.Lang,
	loc *time.Location,
	usageReset func(proto.Session) (time.Time, bool),
	continueAt func(time.Time, time.Time) time.Time,
	logf func(string, ...any),
) bool {
	if c.TurnErrorResumes {
		logf("work %s/%s: not continued: it goes on by itself after the usage limit", e.MachineID, textfmt.Short(e.SessionID))
		e.WakeAt, e.Work.WakeAt = nil, time.Time{}
		return false
	}
	if reset, ok := usageReset(c); ok && reset.After(now) {
		at := continueAt(reset, now)
		e.WakeAt, e.Work.WakeAt, e.Work.ResetsAt = &at, at, reset
		e.Work.Line = turnrecovery.LimitLine(lang, reset, false, now, loc)
		logf("work %s/%s: the usage limit resets at %s now: continued then", e.MachineID, textfmt.Short(e.SessionID), reset.UTC().Format(time.RFC3339))
		return false
	}
	return true
}

// CardsUp lists the manager's live work cards currently registered on the hub, keyed by ID.
func CardsUp(
	ctx context.Context,
	call func(context.Context, string, string, any, any) error,
	deviceAll, listMethod, workCardTool string,
	logf func(string, ...any),
) map[string]proto.Interaction {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	out := map[string]proto.Interaction{}
	if err := call(ctx, deviceAll, listMethod, map[string]any{}, &res); err != nil {
		logf("work: the hub's cards: %v", err)
		return out
	}
	for _, ix := range res.Interactions {
		if ix.ToolName == workCardTool {
			out[ix.ID] = ix
		}
	}
	return out
}

// CardBack decides whether e's persisted card should be restored now, kept for a later tick, or dropped.
func CardBack(
	e db.SessionWork,
	now time.Time,
	ttl time.Duration,
	byConvReply, byModel string,
	guard func() (proto.Session, string),
	sessionGone func(string) bool,
	makeCard func(proto.Session) proto.Interaction,
) (*proto.Interaction, bool) {
	if e.Work.By == byConvReply || e.Work.By == byModel || now.After(e.TurnAt.Add(ttl)) || len(e.Work.Questions) == 0 {
		return nil, false
	}
	c, why := guard()
	if sessionGone(why) {
		return nil, false
	}
	switch why {
	case "", "looked at in herdr":
		ix := makeCard(c)
		return &ix, true
	case "task done":
		return nil, false
	case "moved on":
		if turnrecovery.WentOn(c, e.TurnAt) {
			return nil, false
		}
	}
	return nil, true
}

// SampleWorkCounts tallies visible non-assistant online sessions by state for telemetry sampling.
func SampleWorkCounts(sessions []proto.Session) map[string]any {
	counts := map[string]any{}
	for _, c := range sessions {
		if c.HiddenByDirectory() || c.Assistant || c.State == proto.StateOffline {
			continue
		}
		n, _ := counts[c.State].(int)
		counts[c.State] = n + 1
	}
	return counts
}

// PruneStaleTriageEntries withdraws cards and wakes disabled by updated triage switches.
func PruneStaleTriageEntries(
	entries map[[2]string]*db.SessionWork,
	cards map[string]proto.Interaction,
	enabled, decide bool,
	wakes func(proto.WorkState) bool,
	continues func(proto.WorkState) bool,
	closeoutAskPending string,
) []db.SessionWork {
	var stale []db.SessionWork
	for _, e := range entries {
		off := !wakes(e.Work) && (!enabled || continues(e.Work) || e.Work.On == proto.WaitExternal || e.Work.On == proto.WaitAgent ||
			e.Work.CloseoutAsk == closeoutAskPending)
		if e.InteractionID != "" && (!enabled || !decide) {
			delete(cards, e.InteractionID)
			e.InteractionID, e.Work.InteractionID = "", ""
			stale = append(stale, *e)
		} else if e.WakeAt != nil && off {
			ClearWakeOrRuntimeWait(e)
			stale = append(stale, *e)
		}
	}
	return stale
}

// SortedWorkCards returns live work cards sorted oldest-first.
func SortedWorkCards(cards map[string]proto.Interaction) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(cards))
	for _, ix := range cards {
		out = append(out, ix)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// CollectWorkReportSessions filters and normalizes loaded work entries for the snapshot report.
func CollectWorkReportSessions(
	entries map[[2]string]*db.SessionWork,
	on bool,
	shown func(*proto.WorkState) bool,
	transientReported func(proto.WorkState) bool,
) []assistantwire.SessionWork {
	out := []assistantwire.SessionWork{}
	for _, e := range entries {
		if !shown(&e.Work) {
			continue
		}
		if !on && !transientReported(e.Work) {
			continue
		}
		w := e.Work
		w.CI, w.RetiredAt, w.RetiredTurnAt, w.CloseoutAsk = nil, time.Time{}, time.Time{}, ""
		w.TurnAt = e.TurnAt
		out = append(out, assistantwire.SessionWork{MachineID: e.MachineID, SessionID: e.SessionID, Work: w})
	}
	return out
}

// FinalizeWorkReportSessions drops stale runtime-external entries and sorts deterministically.
func FinalizeWorkReportSessions(sessions []assistantwire.SessionWork, isStale func(assistantwire.SessionWork) bool) []assistantwire.SessionWork {
	sessions = slices.DeleteFunc(sessions, isStale)
	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].MachineID+"/"+sessions[i].SessionID < sessions[j].MachineID+"/"+sessions[j].SessionID
	})
	return sessions
}

// RetireDetachedRetryEntry clears a transient/external retry or legacy retry decision on k
// and marks the work entry retired under the caller's work lock.
func RetireDetachedRetryEntry(
	k [2]string,
	now time.Time,
	entries map[[2]string]*db.SessionWork,
	cards map[string]proto.Interaction,
	gone map[string]time.Time,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
) (*db.SessionWork, string) {
	retired := db.SessionWork{MachineID: k[0], SessionID: k[1]}
	var hiddenCard string
	if current := entries[k]; current != nil {
		retired = *current
		switch {
		case current.Work.On == proto.WaitTransient,
			current.Work.On == proto.WaitUser && current.Retries > 0 && current.Work.ResetsAt.IsZero(),
			IsRuntimeExternalWait(current.Work) || current.Work.CI != nil:
			if _, out := cards[current.InteractionID]; !out {
				hiddenCard = current.InteractionID
			}
			delete(cards, current.InteractionID)
			delete(gone, current.InteractionID)
			retired.Work = proto.WorkState{TurnAt: current.TurnAt}
			retired.WakeAt, retired.InteractionID, retired.Retries = nil, "", 0
			retired.RateLimitRetries, retired.RateLimitLauncher, retired.OwnerContinued = 0, "", false
		case current.WakeAt != nil || current.InteractionID != "" || !current.Work.RetiredAt.IsZero():
			return nil, ""
		}
	}
	if triaging[k] {
		generation[k]++
	}
	retired.Work.RetiredAt, retired.Work.RetiredTurnAt = now, time.Time{}
	retired.UpdatedAt = now
	saved := retired
	entries[k] = &saved
	return &retired, hiddenCard
}

// ObserveWorkStartedEntry updates in-memory work state for a session that started working again.
// Returns ok=false when no persisted work entry needs updating.
func ObserveWorkStartedEntry(
	k [2]string,
	now time.Time,
	newTurn bool,
	sentWindow time.Duration,
	started map[[2]string]time.Time,
	viewed map[[2]string]bool,
	generation map[[2]string]uint64,
	entries map[[2]string]*db.SessionWork,
	sent map[[2]string]time.Time,
	told map[[2]string]time.Time,
	wouldMap map[[2]string]string,
	cards map[string]proto.Interaction,
	clearApproved func(),
) (saved, prev db.SessionWork, card, by, would string, managed, changed, ok bool) {
	started[k] = now
	delete(viewed, k)
	generation[k]++
	e, exists := entries[k]
	if !exists || e.Work.Phase == proto.WorkWorking && e.Work.RetiredAt.IsZero() || !e.Work.RetiredAt.IsZero() && !newTurn {
		return db.SessionWork{}, db.SessionWork{}, "", "", "", false, false, false
	}
	e.Work.RetiredAt, e.Work.RetiredTurnAt = time.Time{}, time.Time{}
	by = "user"
	if now.Sub(sent[k]) < sentWindow {
		by = "hub"
	}
	if by == "user" && clearApproved != nil {
		clearApproved()
	}
	card, prev = e.InteractionID, *e
	would, managed = wouldMap[k], now.Sub(told[k]) < sentWindow
	delete(wouldMap, k)
	if card != "" {
		delete(cards, card)
	}
	changed = e.WakeAt != nil || card != ""
	ClearWake(e)
	e.InteractionID, e.Work.InteractionID = "", ""
	e.UpdatedAt = now.UTC()
	return *e, prev, card, by, would, managed, changed, true
}

// ObserveWorkSeenEntry updates in-memory view tracking when the user inspects (machine, sid) at
// timestamp at, cancelling any pending CI watch for the current view and returning telemetry fields.
func ObserveWorkSeenEntry(
	k [2]string,
	at, now time.Time,
	seen map[[2]string]time.Time,
	started map[[2]string]time.Time,
	viewed map[[2]string]bool,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
	entries map[[2]string]*db.SessionWork,
) (cancelled *db.SessionWork, first bool, phase, on string, turn time.Time) {
	previousSeen := seen[k]
	if at.After(previousSeen) {
		seen[k] = at
	}
	st := started[k]
	currentView := st.IsZero() || !at.Before(st)
	if currentView {
		viewed[k] = true
		if triaging[k] {
			generation[k]++
		}
	}
	e, ok := entries[k]
	if !ok || e.Work.Phase == "" {
		return nil, false, "", "", time.Time{}
	}
	first = previousSeen.Before(e.TurnAt) && !at.Before(e.TurnAt)
	phase, on, turn = string(e.Work.Phase), e.Work.On, e.TurnAt
	if currentView && e.Work.CI != nil && e.WakeAt != nil {
		CancelCIWatch(e)
		e.UpdatedAt = now.UTC()
		saved := *e
		cancelled = &saved
	}
	return cancelled, first, phase, on, turn
}

// ApplyRetireTodoWork retires a session's in-memory work entry, card, and triage generation for a ended todo.
func ApplyRetireTodoWork(
	k [2]string,
	settle bool,
	now time.Time,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
	entries map[[2]string]*db.SessionWork,
	cards map[string]proto.Interaction,
) db.SessionWork {
	if triaging[k] {
		generation[k]++
	}
	e, ok := entries[k]
	if !ok {
		e = &db.SessionWork{MachineID: k[0], SessionID: k[1]}
		entries[k] = e
	}
	if e.InteractionID != "" {
		delete(cards, e.InteractionID)
	}
	RetireTodoWorkEntry(e, settle, now)
	return *e
}

// BindRetiredTurnEntry attaches a stopped turn timestamp to a durable retirement when its retiredAt still matches.
func BindRetiredTurnEntry(
	entries map[[2]string]*db.SessionWork,
	k [2]string,
	retiredAt, turn, now time.Time,
	settle bool,
) (db.SessionWork, bool) {
	current := entries[k]
	if current == nil || current.Work.RetiredAt.IsZero() || !current.Work.RetiredAt.Equal(retiredAt) {
		return db.SessionWork{}, false
	}
	current.Work.RetiredTurnAt = turn
	if settle {
		current.SettledTurnAt = turn
	}
	current.UpdatedAt = now.UTC()
	return *current, true
}

// ApplyApprovalToWork applies a prior user approval for a risky wait when the turn still matches,
// returning keep=false when the stored approval should be cleared.
func ApplyApprovalToWork(w *proto.WorkState, same, covers, riskyThen bool) (keep bool) {
	if !same || !covers || len(w.Questions) > 1 {
		return false
	}
	if w.On == proto.WaitUser && riskyThen {
		w.On, w.Questions = proto.WaitExternal, nil
	}
	return true
}

// BeginTriageTurnLocked evaluates whether (machine, sid) at turn c should enter triage now,
// updating triaging/tried maps when proceeding or returning a recovered retired entry to save.
func BeginTriageTurnLocked(
	k [2]string,
	c proto.Session,
	quotaWait, transient, invalidArg, retired bool,
	entries map[[2]string]*db.SessionWork,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
	retireRetry func(proto.Session, db.SessionWork) (db.SessionWork, bool),
	recordTried func(),
) (proceed bool, gen uint64, last db.SessionWork, had bool, recoveredRow *db.SessionWork) {
	prev, exists := entries[k]
	if c.Assistant && !quotaWait && (!exists || prev.Work.On != proto.WaitTransient) && !transient && !invalidArg {
		return false, 0, db.SessionWork{}, false, nil
	}
	if retired || triaging[k] {
		return false, 0, db.SessionWork{}, false, nil
	}
	recordTried()
	if exists && SameTurn(c.UpdatedAt, prev.TurnAt) && (prev.Work.Phase != "" || prev.Work.By != "") &&
		!turnrecovery.PrematureDoneForLateTransient(c, &prev.Work, transient) {
		if ret, rec := retireRetry(c, *prev); rec {
			return false, 0, db.SessionWork{}, false, &ret
		}
		return false, 0, db.SessionWork{}, false, nil
	}
	triaging[k] = true
	if exists {
		last = *prev
	}
	return true, generation[k], last, exists, nil
}

// ScanWorkTickEntries partitions persisted work entries into due wakes, protected-quota candidates,
// waiting-agent entries, and open cards, and advances periodic sample/prune/backfill watermarks.
func ScanWorkTickEntries(
	entries map[[2]string]*db.SessionWork,
	now time.Time,
	full bool,
	sampleAt, pruneAt, backfillAt *time.Time,
	sampleGap, backfillEvery time.Duration,
) (due, quotaDue, waits, cards [][2]string, agents map[[2]string]proto.WorkAgent, sample, prune, backfill bool) {
	agents = map[[2]string]proto.WorkAgent{}
	for k, e := range entries {
		switch {
		case !full:
			if e.WakeAt != nil && !e.WakeAt.After(now) && e.Work.CI == nil {
				if e.Work.On == proto.WaitTransient {
					due = append(due, k)
				} else if !e.Work.ResetsAt.IsZero() {
					quotaDue = append(quotaDue, k) // classify outside work.mu; ordinary workers remain untouched
				}
			}
		case e.WakeAt != nil && !e.WakeAt.After(now):
			due = append(due, k)
		case e.WakeAt != nil && e.Work.On == proto.WaitAgent && e.Work.Agent != nil:
			waits, agents[k] = append(waits, k), *e.Work.Agent
		case e.InteractionID != "":
			cards = append(cards, k)
		}
	}
	if sample = full && now.Sub(*sampleAt) >= sampleGap; sample {
		*sampleAt = now
	}
	if prune = now.Sub(*pruneAt) >= 24*time.Hour; prune {
		*pruneAt = now
	}
	if backfill = now.Sub(*backfillAt) >= backfillEvery; backfill {
		*backfillAt = now
	}
	return due, quotaDue, waits, cards, agents, sample, prune, backfill
}
