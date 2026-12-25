package supervisequeue

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ErrFindingsRequireOptIn is returned when a non-empty findings list is sent on an ordinary writable task.
var ErrFindingsRequireOptIn = errors.New(`report_to_supervisor findings require a task started with multi_issue_report: true (or a read-only task); omit "findings" on ordinary writable tasks and put those details in "text" and "evidence" (example: {"kind":"done","text":"...","evidence":["..."]})`)

// workerReportTime accepts an empty string only at worker-report admission.
type workerReportTime struct{ time.Time }

func (t *workerReportTime) UnmarshalJSON(raw []byte) error {
	if string(raw) == `""` {
		*t = workerReportTime{}
		return nil
	}
	return t.Time.UnmarshalJSON(raw)
}

// DecodeWorkerReport treats recognized client placeholders as omitted arguments and normalizes
// unambiguous formatting variants (enum casing and surrounding whitespace).
func DecodeWorkerReport(raw json.RawMessage) (assistantwire.WorkerReportArgs, error) {
	var a assistantwire.WorkerReportArgs
	// Shadow only the admission-normalized fields; keep shared wire codecs strict.
	input := struct {
		*assistantwire.WorkerReportArgs
		ReportedAt workerReportTime `json:"reported_at"`
		Wait       *struct {
			assistantwire.TaskWaitState
			Until workerReportTime `json:"until"`
		} `json:"wait_state"`
	}{WorkerReportArgs: &a}
	if err := json.Unmarshal(raw, &input); err != nil {
		return assistantwire.WorkerReportArgs{}, err
	}
	a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
	a.Verdict = strings.ToLower(strings.TrimSpace(a.Verdict))
	a.ReportedAt = input.ReportedAt.Time
	if a.Phase != nil {
		norm := assistantwire.TaskPhase(strings.ToLower(strings.TrimSpace(string(*a.Phase))))
		if norm == "" {
			a.Phase = nil
		} else {
			*a.Phase = norm
		}
	}
	for i := range a.Criteria {
		a.Criteria[i].State = assistantwire.CriterionReportState(strings.ToLower(strings.TrimSpace(string(a.Criteria[i].State))))
		for j := range a.Criteria[i].Artifacts {
			a.Criteria[i].Artifacts[j].Kind = assistantwire.CriterionArtifactKind(strings.ToLower(strings.TrimSpace(string(a.Criteria[i].Artifacts[j].Kind))))
		}
	}
	var padded bool
	if w := input.Wait; w != nil {
		w.TaskWaitState.WaitingOn = assistantwire.WaitKind(strings.ToLower(strings.TrimSpace(string(w.WaitingOn))))
		w.TaskWaitState.Target.Kind = assistantwire.WaitTargetKind(strings.ToLower(strings.TrimSpace(string(w.TaskWaitState.Target.Kind))))
		w.TaskWaitState.Until = w.Until.Time
		if (a.Phase == nil || *a.Phase != assistantwire.TaskPhaseWaiting) &&
			(w.WaitingOn == "" || w.WaitingOn.Valid()) && (w.Target.Kind == "" || w.Target.Kind.Valid()) &&
			strings.TrimSpace(w.Reason) == "" && strings.TrimSpace(w.Target.Ref) == "" && strings.TrimSpace(w.Target.Summary) == "" {
			padded = true
		} else {
			a.Wait = &w.TaskWaitState
		}
	}
	if h := a.Handoff; h != nil && *h == (assistantwire.TaskHandoffReceipt{}) {
		a.Handoff, padded = nil, true
	}
	if w := a.Watch; w != nil && isWorkerWatchPlaceholder(*w) {
		a.Watch, padded = nil, true
	}
	// A standalone empty quiet_until explicitly clears a previously declared window.
	if padded && a.QuietUntil != nil && *a.QuietUntil == "" {
		a.QuietUntil = nil
	}
	return a, nil
}

// ValidateReportKind checks the normalized report kind and returns an actionable error when invalid.
func ValidateReportKind(kind string) error {
	switch kind {
	case "progress", "question", "blocked", "done":
		return nil
	case "":
		return fmt.Errorf(`kind must be progress, question, blocked or done; required fields: "kind" and "text"; example: %s`, reportMinimalExample)
	default:
		return fmt.Errorf(`kind must be progress, question, blocked or done (got %q); example: %s`, kind, reportMinimalExample)
	}
}

// ValidateReportText trims the report body and returns an actionable error when empty.
func ValidateReportText(raw string) (string, error) {
	full := strings.TrimSpace(raw)
	if full == "" {
		return "", fmt.Errorf(`text is empty; required fields: "kind" and non-empty "text"; example: %s`, reportMinimalExample)
	}
	return full, nil
}

// AdmitReportFindings checks findings after the caller has resolved the effective report kind.
func AdmitReportFindings(a *assistantwire.WorkerReportArgs) error {
	if a.Findings == nil || a.Handoff == nil && (a.Kind == "done" || a.Kind == "blocked") {
		return nil
	}
	if len(*a.Findings) != 0 {
		return errors.New(`investigation findings are for the task's done or blocked report (not progress, question, or handoff_receipt); omit "findings" here or report them with kind "done" or "blocked"`)
	}
	a.Findings = nil
	return nil
}

// AdmitInvestigationOptIn validates non-empty findings against stage readonly status and investigation opt-in.
// Readonly stages auto-initialize Supervision.Investigation during recordInvestigationFindings.
func AdmitInvestigationOptIn(a assistantwire.WorkerReportArgs, readonly, hasInvestigation bool) error {
	if a.Findings != nil && len(*a.Findings) > 0 && !readonly && !hasInvestigation {
		return ErrFindingsRequireOptIn
	}
	return nil
}

func isWorkerWatchPlaceholder(w assistantwire.AgentWatchRequest) bool {
	c := w.Condition
	if c.Machine != "" || c.Command != "" || w.Target != "" || w.Wake != "" ||
		c.Match != "" || len(c.MatchAny) != 0 || c.MatchRegex != "" || c.Risk != "" || c.ExitCode != 0 {
		return false
	}
	// A client may fill schema defaults, minimums or a trigger without an observation.
	if c.MaxWaitS != 0 && c.MaxWaitS != -1 || c.StallAfterS != 0 && c.StallAfterS != -1 ||
		c.Interval != 0 && c.Interval != 60 && c.Interval != 300 ||
		c.Timeout != 0 && c.Timeout != 1 && c.Timeout != 5 && c.Timeout != 30 {
		return false
	}
	switch c.Trigger {
	case "", "exit_code", "changed", "match", "match_any", "match_regex":
	default:
		return false
	}
	if w.Until == "" {
		return true
	}
	// A well-formed timestamp alone does not identify an observation.
	_, err := time.Parse(time.RFC3339, w.Until)
	return err == nil
}
