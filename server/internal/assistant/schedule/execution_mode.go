package schedule

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errUnsupportedTaskMode = i18n.Err("assistant-schedule.unsupported_mode")

// The original task collection defaults to Agent definitions. Reject unknown
// modes before a prompt, a model or a session can be selected.
func (t Task) agentMode() bool     { return t.Mode == "" || t.Mode == proto.TaskModeAgent }
func (t Task) scriptMode() bool    { return t.Mode == proto.TaskModeScript }
func (t Task) supportedMode() bool { return t.agentMode() || t.scriptMode() }

// Reject script payloads on the legacy routes even when a prompt is present.
func checkAgentInput(raw map[string]json.RawMessage) error {
	seen := false
	for name, value := range raw {
		switch {
		case strings.EqualFold(name, "script"):
			return errUnsupportedTaskMode
		case strings.EqualFold(name, "mode"):
			var mode *string
			if seen || json.Unmarshal(value, &mode) != nil || mode == nil || !(Task{Mode: *mode}).agentMode() {
				return errUnsupportedTaskMode
			}
			seen = true
		}
	}
	return nil
}

// A manual run owns the latest attempt, while an automatic calendar
// occurrence remains anchored to the last admitted calendar start.
func (t Task) occurrenceStart(calendar bool) time.Time {
	if calendar {
		return t.calendarThrough()
	}
	return t.LastRun
}

// Bind new waits to the saved definition. One-off admission itself disables
// the task, and advancing an interval must not invalidate its own wait.
func dispatchDefinition(t Task) string {
	if t.Repeat == RepeatOnce {
		t.Enabled = false
	}
	data, _ := json.Marshal([]string{taskDefinitionDigest(t), t.MachineID, t.Mode, t.ArmedAt.UTC().Format(time.RFC3339Nano)})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (d *ScheduledRunDispatch) matchesDefinition(t Task) bool {
	return d.Definition == "" || d.Definition == dispatchDefinition(t)
}

// An explicit launch can coincide exactly with the scheduled time. Only a
// briefing intentionally collapses both requests into one delivery.
func occurrenceKey(id string, manual, briefing bool) string {
	if manual && !briefing {
		return "manual\x00" + id
	}
	return id
}
