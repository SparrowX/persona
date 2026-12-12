package assistant

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/db"
)

// parkWaitReading is immutable once appended to Reviews. It deliberately excludes
// clocks, Agent turns, report prose and supervisor review notes.
type parkWaitReading struct {
	Kind            string   `json:"kind"`
	Target          string   `json:"target"`
	ReportedBlocker bool     `json:"reported_blocker,omitempty"`
	Blocker         string   `json:"blocker"`
	Criteria        []string `json:"criteria,omitempty"`
	Artifacts       []string `json:"artifacts,omitempty"`
	Count           int      `json:"count"`
}

var normalizeParkBlocker = parkwatch.NormalizeBlocker

func reminderOnlyPark(e *ParkEvidence) bool {
	return e != nil && (e.Kind == "pr_event" || e.PREvent != "" || e.Kind == "merge_review" || e.Kind == "person_reply")
}

func latestParkReading(v *Supervision) *TaskReview {
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if v.Reviews[i].Verdict == reviewParked {
			return &v.Reviews[i]
		}
	}
	return nil
}

// Evidence prose (including a newly timestamped queue reading) is not a product.
// Keep explicit artifact declarations and stable URL/path/commit references only.
func parkReportArtifact(s string) bool {
	if validWebURL(s) != "" || strings.HasPrefix(s, "/") {
		return true
	}
	kind, ref, ok := strings.Cut(s, " ")
	if ok && strings.TrimSpace(ref) != "" && slices.Contains([]string{"pr", "commit", "branch", "doc", "build", "url", "file"}, strings.ToLower(kind)) {
		return true
	}
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func (v *Supervision) captureParkReading(p Parked, checks []ReviewCheck) *parkWaitReading {
	prev := latestParkReading(v)
	reading := &parkWaitReading{Blocker: normalizeParkBlocker(p.Reason), Count: 1}
	if p.Evidence != nil {
		reading.Kind, reading.Target = p.Evidence.Kind, strings.TrimSpace(p.Evidence.Target)
	}
	// Apply the incoming checks to a private projection, without changing the ledger
	// until admission succeeds. Only criterion identity/state count, not read times.
	projection := &Supervision{DoneWhen: v.DoneWhen, Criteria: db.AlignTodoCriteria(v.DoneWhen, v.Criteria)}
	projection.applyChecks(checks, v.UpdatedAt, "")
	for _, c := range projection.Criteria {
		reading.Criteria = append(reading.Criteria, c.Criterion+"="+c.State)
	}
	slices.Sort(reading.Criteria)
	if prev != nil && prev.WaitReading != nil {
		reading.Artifacts = slices.Clone(prev.WaitReading.Artifacts)
		if prev.WaitReading.ReportedBlocker {
			reading.Blocker, reading.ReportedBlocker = prev.WaitReading.Blocker, true
		}
	}
	if v.Progress != nil {
		for _, e := range v.Progress.Evidence {
			if e = strings.TrimSpace(e); parkReportArtifact(e) {
				reading.Artifacts = append(reading.Artifacts, e)
			}
		}
		// Persona work reports may name products inline instead of in evidence.
		text := v.Progress.Detail
		if text == "" {
			text = v.Progress.Text
		}
		// Prefer the Agent's explicit blocker over the supervisor's review wording.
		// Merely rewriting a review reason must not hide an unchanged queue result.
		for _, field := range []string{"Waiting", "Missing"} {
			found := false
			for _, line := range strings.Split(text, "\n") {
				key, value, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")), ":")
				if ok && strings.EqualFold(strings.TrimSpace(key), field) && strings.TrimSpace(value) != "" {
					reading.Blocker, reading.ReportedBlocker = normalizeParkBlocker(value), true
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		for _, line := range strings.Split(text, "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")), ":")
			if ok && strings.EqualFold(strings.TrimSpace(key), "Artifact") && parkReportArtifact(strings.TrimSpace(value)) {
				reading.Artifacts = append(reading.Artifacts, strings.TrimSpace(value))
			}
		}
	}
	slices.Sort(reading.Artifacts)
	reading.Artifacts = slices.Compact(reading.Artifacts)
	if prev == nil || prev.WaitReading == nil {
		return reading
	}
	before := prev.WaitReading
	if reading.Kind == before.Kind && reading.Target == before.Target && reading.Blocker == before.Blocker &&
		slices.Equal(reading.Criteria, before.Criteria) && slices.Equal(reading.Artifacts, before.Artifacts) {
		reading.Count = before.Count + 1
	}
	return reading
}

func (v *Supervision) nextParkReading(p Parked, checks []ReviewCheck) (*parkWaitReading, error) {
	reading := v.captureParkReading(p, checks)
	prev := latestParkReading(v)
	if reading.Count < 2 || reminderOnlyPark(p.Evidence) {
		return reading, nil
	}
	if reading.Count >= 3 {
		var readings []string
		for _, r := range v.Reviews {
			if r.WaitReading == nil {
				continue
			}
			data, _ := json.Marshal(r.WaitReading)
			readings = append(readings, r.At.Format("2006-01-02T15:04:05Z07:00")+": "+string(data))
		}
		data, _ := json.Marshal(reading)
		return nil, fmt.Errorf("parked refused: no progress: %d consecutive identical results across Agent turns. Use needs_user with Change approach / Keep waiting, why_owner, reason, recommend, options and cost_of_waiting. Readings: %s; proposed: %s", reading.Count, strings.Join(readings, "; "), data)
	}
	if strings.TrimSpace(p.Reason) == strings.TrimSpace(prev.Reason) {
		return nil, fmt.Errorf("parked refused: no progress: %d consecutive identical results; change approach recommended. This task_review parked reason must differ from the previous reason %q; another Agent turn does not reset the reading", reading.Count, prev.Reason)
	}
	return reading, nil
}

func parkProgressWarning(r *TaskReview) string {
	if r.WaitReading == nil || r.WaitReading.Count < 2 {
		return ""
	}
	if reminderOnlyPark(r.Evidence) {
		return fmt.Sprintf("; No progress: %d consecutive identical results; change approach recommended. External event wait: reminder only, no hard re-park limit.", r.WaitReading.Count)
	}
	return fmt.Sprintf("; No progress: %d consecutive identical results; change approach recommended. This task_review parked reason must differ from the previous reason. Agent turns do not reset this count.", r.WaitReading.Count)
}
