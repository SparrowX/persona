package proto

import (
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/wireids"
)

// MethodScheduledScript is the node RPC that runs one owner-approved scheduled script.
const MethodScheduledScript = "scheduled.script"

// ScheduledScriptApprovalTool names the owner-only permission card used to
// review and authorize a scheduled script definition.
const ScheduledScriptApprovalTool = "scheduled_script"

// TaskModeAgent and TaskModeScript identify a scheduled task's execution mode.
const (
	TaskModeAgent  = "agent"
	TaskModeScript = "script"
)

// ScheduledScript is an internal, immutable-by-value description of a POSIX
// shell program. Version one always reads the reviewed source from stdin.
type ScheduledScript struct {
	MachineID      wireids.MachineID `json:"machine_id"`
	Interpreter    string            `json:"interpreter"`
	Source         string            `json:"source"`
	Args           []string          `json:"args,omitempty"`
	Directory      string            `json:"directory"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	Output         string            `json:"output"`
}

// ScheduledScriptApproval is the manager-issued digest binding a direct owner
// card decision to the immutable scheduled script scope.
type ScheduledScriptApproval struct {
	Digest     string                `json:"digest"`
	CardID     wireids.InteractionID `json:"card_id"`
	ApprovedAt time.Time             `json:"approved_at"`
}

// ScheduledScriptSpec holds the persisted configuration and owner approval
// record for a Mode="script" scheduled task. Clients cannot supply or widen
// Approval; only the manager's owner-card resolution path sets it.
type ScheduledScriptSpec struct {
	Program     ScheduledScript          `json:"program"`
	Owner       string                   `json:"owner,omitempty"`
	Consumer    string                   `json:"consumer,omitempty"`
	AllowManual bool                     `json:"allow_manual,omitempty"`
	EventSource string                   `json:"event_source,omitempty"`
	Generation  uint64                   `json:"generation,omitempty"`
	Approval    *ScheduledScriptApproval `json:"approval,omitempty"`
}

const (
	ScriptExitOnly    = "exit_only"
	ScriptJSON        = "json_v1"
	ScriptOutputLimit = 64 << 10
)

// Valid checks the execution envelope on both sides of the node boundary.
// The manager separately checks the owner's decision and dispatch authority.
func (s ScheduledScript) Valid() bool {
	valid := func(v string) bool { return utf8.ValidString(v) && !strings.ContainsRune(v, 0) }
	machine := string(s.MachineID)
	if !valid(machine) || len(machine) > 256 || strings.TrimSpace(machine) == "" || machine != strings.TrimSpace(machine) ||
		s.Interpreter != "/bin/sh" || !valid(s.Source) || len(s.Source) > 64<<10 || strings.TrimSpace(s.Source) == "" ||
		!valid(s.Directory) || len(s.Directory) > 4096 || !path.IsAbs(s.Directory) || path.Clean(s.Directory) != s.Directory ||
		s.TimeoutSeconds < 1 || s.TimeoutSeconds > 120 || len(s.Args) > 32 ||
		(s.Output != ScriptExitOnly && s.Output != ScriptJSON) {
		return false
	}
	total := 0
	for _, arg := range s.Args {
		total += len(arg)
		if !valid(arg) || len(arg) > 4096 || total > 16<<10 {
			return false
		}
	}
	return true
}

// Valid checks the structural invariants of a persisted script specification.
// It does not verify owner authorization; the scheduler validates the grant digest.
func (s ScheduledScriptSpec) Valid() bool {
	for _, id := range []string{s.Owner, s.Consumer} {
		if !utf8.ValidString(id) || len(id) > 512 || strings.ContainsRune(id, 0) || strings.TrimSpace(id) != id {
			return false
		}
	}
	if !s.Program.Valid() {
		return false
	}
	if s.EventSource != "" && (s.Program.Output != ScriptJSON || !ValidScriptEventSource(s.EventSource)) {
		return false
	}
	if s.Program.Output == ScriptExitOnly {
		return s.Owner == "" && s.Consumer == ""
	}
	return s.Owner != "" && s.Consumer != ""
}

// ValidScriptEventSource accepts one explicit internal event name. Wildcards,
// lists and display text must never widen an approved trigger.
func ValidScriptEventSource(name string) bool {
	if len(name) == 0 || len(name) > 64 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ScheduledScriptResult carries no diagnostic text. A zero-value or partial
// reply can never be mistaken for a confirmed successful execution.
type ScheduledScriptResult struct {
	Completed      bool   `json:"completed"`
	ExitCode       *int   `json:"exit_code"`
	Stdout         []byte `json:"stdout,omitempty"`
	Overflow       bool   `json:"overflow,omitempty"`
	HadDiagnostics bool   `json:"had_diagnostics,omitempty"`
}
