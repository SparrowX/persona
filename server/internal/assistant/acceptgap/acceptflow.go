package acceptgap

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Gap is one explicit unmet acceptance gap: a review check that is not met, or a
// structured Closeout Missing/Waiting line. Fields stay unexported with accessors so the
// package adds no exported-field record.
type Gap struct {
	text       string
	criterion  string
	evidence   string
	checkIndex int
	source     string
}

// Text is the gap wording checked against deferred scope and linked follow-up text.
func (g Gap) Text() string { return g.text }

// Criterion is the stable current done_when criterion matched to the gap, when one exists.
func (g Gap) Criterion() string { return g.criterion }

// Evidence is the check evidence recorded with an unmet criterion gap.
func (g Gap) Evidence() string { return g.evidence }

// CheckIndex is the one-based review check index that produced the gap; zero for a Closeout gap.
func (g Gap) CheckIndex() int { return g.checkIndex }

// Source names the structured field that produced the gap for refusal diagnostics.
func (g Gap) Source() string { return g.source }

func (g Gap) closeout() bool { return g.source == "Closeout Missing" || g.source == "Closeout Waiting" }

// CriterionGap returns the gap for an explicitly unmet review check. Met: true check evidence
// wording is advisory only and never creates a gap here.
func CriterionGap(check assistantwire.ReviewCheck, index int, doneWhen []string) (Gap, bool) {
	if check.Met {
		return Gap{}, false
	}
	return Gap{
		text:       check.Criterion,
		criterion:  StableCriterion(check.Criterion, doneWhen),
		evidence:   check.Evidence,
		checkIndex: index + 1,
		source:     "unmet criterion",
	}, true
}

// CloseoutGaps returns structured gaps for one parsed Closeout's Missing and Waiting lines.
func CloseoutGaps(missing, waiting string) []Gap {
	var missingLines, waitingLines []string
	if missing != "" {
		missingLines = append(missingLines, missing)
	}
	if waiting != "" {
		waitingLines = append(waitingLines, waiting)
	}
	return CloseoutGapLines(missingLines, waitingLines)
}

// CloseoutGapLines returns one structured gap per non-empty Missing and Waiting line, in order.
// Repeated lines are distinct gaps: disposing of one never disposes of another.
func CloseoutGapLines(missing, waiting []string) []Gap {
	gaps := make([]Gap, 0, len(missing)+len(waiting))
	for _, line := range missing {
		if line != "" {
			gaps = append(gaps, Gap{text: line, source: "Closeout Missing"})
		}
	}
	for _, line := range waiting {
		if line != "" {
			gaps = append(gaps, Gap{text: line, source: "Closeout Waiting"})
		}
	}
	return gaps
}

// Disposition is the supervisor's deferred-scope, linked follow-up or covered-by hand-off.
// Fields stay unexported and are built through NewDisposition and With* methods.
type Disposition struct {
	scope         string
	followUpID    string
	followUpTitle string
	followUp      []string
	followUpKnown bool
	coveredByID   string
	coveredBy     []string
	doneWhen      []string
}

// NewDisposition builds a gap disposition for checks evaluated against doneWhen.
func NewDisposition(doneWhen []string, scope, followUpID string) Disposition {
	return Disposition{scope: scope, followUpID: followUpID, doneWhen: doneWhen}
}

// WithFollowUp attaches the linked follow-up's title, notes and done_when criteria as coverage text.
func (d Disposition) WithFollowUp(title, notes string, criteria ...string) Disposition {
	d.followUpTitle = title
	d.followUp = FollowUpParts(title, notes, criteria...)
	d.followUpKnown = true
	return d
}

// WithCoveredBy records an open task that carries the remaining work as an explicit disposition,
// together with the carrier's own title, notes and done_when criteria so each gap is checked
// against the work that task actually carries.
func (d Disposition) WithCoveredBy(id, title, notes string, criteria ...string) Disposition {
	d.coveredByID = strings.TrimSpace(id)
	d.coveredBy = FollowUpParts(title, notes, criteria...)
	return d
}

// WithDoneWhen updates the current criteria the disposition resolves against.
func (d Disposition) WithDoneWhen(doneWhen []string) Disposition {
	d.doneWhen = doneWhen
	return d
}

// FollowUpID is the linked follow-up's to-do id, empty when none was named.
func (d Disposition) FollowUpID() string { return d.followUpID }

// FollowUpKnown reports whether a follow-up id was supplied and its coverage text attached.
func (d Disposition) FollowUpKnown() bool { return d.followUpKnown }

// Covers reports whether the disposition names gap through deferred scope, linked follow-up text
// or a registered covered-by task. A covered-by carrier or linked follow-up only covers a
// structured Closeout gap when the carrier's own scope carries that item; a scope match alone
// never lets an unrelated task absorb the gap.
func (d Disposition) Covers(gap Gap) bool {
	if d.coveredByID != "" && d.coveredByCovers(gap) {
		return true
	}
	if gap.closeout() {
		return d.closeoutFollowUpCovers(gap)
	}
	parts := d.followUp
	if !d.followUpKnown {
		parts = nil
	}
	return CoversWithTitle(d.scope, d.followUpID, d.followUpTitle, parts, gap.text, gap.criterion)
}

func (d Disposition) coveredByCovers(gap Gap) bool {
	if d.coveredByID == "" || len(d.coveredBy) == 0 {
		return false
	}
	return strictAnyPart(d.coveredBy, gap.text) || gap.criterion != "" && strictAnyPart(d.coveredBy, gap.criterion)
}

func (d Disposition) closeoutFollowUpCovers(gap Gap) bool {
	if d.followUpID == "" || strings.TrimSpace(d.scope) == "" || !d.followUpKnown || len(d.followUp) == 0 {
		return false
	}
	// Both sides must bind to THIS gap independently. A title covering the gap must not be paired with an
	// unrelated deferred_scope/notes split (e.g. title "Verify backups" + scope/notes "Update documentation").
	scopeCovers, carrierCovers := false, false
	for _, s := range ScopeParts(d.scope) {
		if CoversRequirement(gap.text, s) {
			scopeCovers = true
			break
		}
	}
	for _, part := range d.followUp {
		if CoversRequirement(gap.text, part) {
			carrierCovers = true
			break
		}
	}
	return scopeCovers && carrierCovers
}

// strictCheckBridgeCovered reports whether an unmet check's stable criterion may contribute its criterion
// text to the Closeout bridge set. Unverified check.Evidence is NEVER bridgeable: evidence can describe a
// different item than the criterion and must not blank out another Closeout gap. A linked follow-up needs BOTH
// the deferred scope and the carrier task's own content to cover the criterion; a covered-by carrier is the sole
// hand-off and must strictly carry the criterion itself. Scope-only coverage can never bridge a Closeout gap
// through an unrelated carrier.
func (d Disposition) strictCheckBridgeCovered(gap Gap) bool {
	targets := []string{gap.text}
	if gap.criterion != "" && gap.criterion != gap.text {
		targets = append(targets, gap.criterion)
	}
	if d.coveredByID != "" {
		if len(d.coveredBy) == 0 {
			return false
		}
		for _, target := range targets {
			if target != "" && strictAnyPart(d.coveredBy, target) {
				return true
			}
		}
		return false
	}
	if d.followUpID == "" || strings.TrimSpace(d.scope) == "" || !d.followUpKnown || len(d.followUp) == 0 {
		return false
	}
	scopeParts := ScopeParts(d.scope)
	for _, target := range targets {
		if target == "" {
			continue
		}
		// Both sides must cover the criterion itself; neither scope alone nor carrier alone qualifies.
		if !strictAnyPart(scopeParts, target) || !strictAnyPart(d.followUp, target) {
			return false
		}
	}
	return true
}

// AcceptedGapCheck holds the Closeout gaps read at pre-check so the write boundary can
// re-validate them against refreshed follow-up text, and the workers whose final report could not be read.
type AcceptedGapCheck struct {
	gaps    []Gap
	unread  []UnreadReport
	checked bool
}

// NewAcceptedGapCheck binds the read Closeout gaps for write-boundary revalidation.
func NewAcceptedGapCheck(gaps []Gap, unread ...UnreadReport) AcceptedGapCheck {
	return AcceptedGapCheck{gaps: gaps, unread: unread, checked: true}
}

// UnreadReport is a linked worker whose latest turn could not be read for its final Closeout report: who it is (its
// title and its computer's name, for people), and what the read and the computer say (UnreadKind).
type UnreadReport struct {
	worker, computer string
	kind             UnreadKind
}

// UnreadKind says why a worker's final report could not be read. Only UnreadGone and UnreadNoTranscript let an
// acceptance go on without it; the stopped-worker check has settled the worker's round by then. The zero UnreadKind is
// UnreadMaybeLater.
type UnreadKind struct{ name string }

var (
	// UnreadMaybeLater: the computer is away, its session list is not complete yet, the read timed out or failed some
	// other way. The report might still be read.
	UnreadMaybeLater = UnreadKind{}
	// UnreadGone: the computer, connected with its session list complete, does not list the session, confirms it has no
	// such session, and the read said not_found.
	UnreadGone = UnreadKind{"gone"}
	// UnreadNoTranscript: the computer, connected with its session list complete, lists the session, and either the
	// session says it cannot be read or the read said not_found: its runtime keeps no transcript.
	UnreadNoTranscript = UnreadKind{"no transcript"}
	// UnreadTooLarge: the node says the transcript is too large to read (transcript_too_large). The report is there, so
	// the acceptance is refused, but trying again will not read it.
	UnreadTooLarge = UnreadKind{"too large"}
)

// ClassifyUnread is the kind of a failed read. fresh: the computer is connected with its session list complete;
// listed: it lists the session; code: the node's error code for the read ("" for none); unreadable: the listed session
// says it cannot be read; confirmMissing asks the computer itself whether the session exists (only when that can change
// the answer). Only the node's codes are read, never an error's text: not_found and session_gone both say the node has
// no such session or transcript.
func ClassifyUnread(fresh, listed bool, code string, unreadable bool, confirmMissing func() bool) UnreadKind {
	notFound := code == "not_found" || code == "session_gone"
	switch {
	case code == "transcript_too_large":
		return UnreadTooLarge
	case !fresh:
		return UnreadMaybeLater
	case listed && (unreadable || notFound):
		return UnreadNoTranscript
	case !listed && notFound && confirmMissing():
		return UnreadGone
	}
	return UnreadMaybeLater
}

// NewUnreadReport records one worker whose final report could not be read.
func NewUnreadReport(worker, computer string, kind UnreadKind) UnreadReport {
	return UnreadReport{worker: worker, computer: computer, kind: kind}
}

func (u UnreadReport) name() string { return fmt.Sprintf("the agent %q on %s", u.worker, u.computer) }

// UnreadError refuses the acceptance while a worker's final report could not be read and might still be, or is too
// large to read; nothing was written. Workers whose session is gone or whose runtime keeps no transcript do not hold
// it: SkippedNote says so.
func (g AcceptedGapCheck) UnreadError(todoID string) error {
	var later, large []string
	for _, u := range g.unread {
		switch u.kind {
		case UnreadMaybeLater:
			later = append(later, u.name())
		case UnreadTooLarge:
			large = append(large, u.name())
		}
	}
	var why []string
	if len(later) > 0 {
		why = append(why, fmt.Sprintf("the final Closeout report of %s could not be read in full; retry task_review once that computer is connected and has listed its sessions (or record what is known with user_check or outcome cannot)", strings.Join(later, ", ")))
	}
	if len(large) > 0 {
		why = append(why, fmt.Sprintf("the final Closeout report of %s is too large to read, and trying again will not read it: record the result with user_check or outcome cannot", strings.Join(large, ", ")))
	}
	if len(why) == 0 {
		return nil
	}
	return fmt.Errorf("task %s: %s; nothing was written", todoID, strings.Join(why, "; "))
}

// SkippedNote is one sentence per worker whose final report an acceptance went on without, saying why it was not read
// and what its round was settled on ("" when none), for the review's answer and its stored record.
func (g AcceptedGapCheck) SkippedNote() string {
	var b strings.Builder
	for _, u := range g.unread {
		why := map[UnreadKind]string{UnreadGone: "its session no longer exists", UnreadNoTranscript: "its runtime keeps no transcript"}[u.kind]
		if why != "" {
			fmt.Fprintf(&b, " The final report of %s was not read because %s; its round was settled from the session list and its earlier judgments.", u.name(), why)
		}
	}
	return b.String()
}

// Recheck re-validates the captured Closeout gaps against refreshed disposition text.
func (g AcceptedGapCheck) Recheck(checks []assistantwire.ReviewCheck, note, reason string, d Disposition, match func(text, gap string) bool) error {
	if !g.checked {
		return nil
	}
	return AcceptedGapError(checks, g.gaps, note, reason, d, match)
}

// AcceptedGapError refuses a bare accepted while an explicit unmet criterion or a structured
// Closeout Missing/Waiting line lacks a recorded disposition.
func AcceptedGapError(checks []assistantwire.ReviewCheck, closeout []Gap, note, reason string, d Disposition, match func(text, gap string) bool) error {
	declineText := note + "\n" + reason
	var coveredCheckTexts []string
	for i, check := range checks {
		if check.Met {
			// A reviewer-verified criterion is a legitimate cross-source bridge reference: its wording may
			// reconcile a verbose or reworded Closeout line. Only the criterion is used; Met:true evidence stays
			// advisory and never bridges.
			criterion := strings.TrimSpace(check.Criterion)
			if stable := StableCriterion(criterion, d.doneWhen); stable != "" {
				criterion = stable
			}
			if criterion != "" {
				coveredCheckTexts = append(coveredCheckTexts, check.Criterion, criterion)
			}
			continue
		}
		gap, ok := CriterionGap(check, i, d.doneWhen)
		if !ok {
			continue
		}
		if !d.Covers(gap) && !Declines(declineText, gap.text, gap.criterion, match) {
			return RefusalError(gap.source, gap.checkIndex, gap.text, gap.criterion)
		}
		// Only a check criterion bound by both the deferred scope and the carrier's own content may bridge
		// a Closeout gap; unverified evidence is deliberately excluded so an evidence wording can never
		// absorb a different Missing line.
		if d.strictCheckBridgeCovered(gap) {
			coveredCheckTexts = append(coveredCheckTexts, gap.text, gap.criterion)
		}
	}
	for _, gap := range closeout {
		if d.Covers(gap) || BridgesCoveredGap(gap.text, coveredCheckTexts) || Declines(declineText, gap.text, gap.criterion, match) {
			continue
		}
		return RefusalError(gap.source, gap.checkIndex, gap.text, gap.criterion)
	}
	return nil
}

// CompleteCriteria returns a proof copy of checks where each unmet criterion with a recorded
// disposition is temporarily marked met for criteria-shape validation. The original audit is
// never replaced with this copy.
func CompleteCriteria(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, d Disposition, match func(text, gap string) bool) []assistantwire.ReviewCheck {
	proof := slices.Clone(checks)
	declineText := note + "\n" + reason
	for i, check := range proof {
		gap, unfinished := CriterionGap(check, i, doneWhen)
		if unfinished && (d.Covers(gap) || Declines(declineText, gap.text, gap.criterion, match)) {
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return proof
}
