package nodekit

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const maxPendingBoundaryEntries = 512

// PendingBoundaryBook holds bounded structured boundary constraints that arrived before a
// session's persisted record was loaded or created. Callers synchronize under their state mutex.
type PendingBoundaryBook struct {
	entries map[string]*proto.BoundaryConstraints
}

// Get returns any pending active boundary constraints for id.
func (b *PendingBoundaryBook) Get(id string) *proto.BoundaryConstraints {
	if b == nil || id == "" {
		return nil
	}
	return b.entries[id].Clone()
}

// Delete removes any pending boundary entry for id.
func (b *PendingBoundaryBook) Delete(id string) {
	if b == nil || id == "" {
		return
	}
	delete(b.entries, id)
}

// Record stores or monotonically merges active boundary constraints for id until a session row exists.
func (b *PendingBoundaryBook) Record(id string, bc *proto.BoundaryConstraints) {
	if b == nil || id == "" || !bc.Active() {
		return
	}
	if b.entries == nil {
		b.entries = map[string]*proto.BoundaryConstraints{}
	}
	if _, exists := b.entries[id]; !exists && len(b.entries) >= maxPendingBoundaryEntries {
		return
	}
	b.entries[id] = proto.MergeBoundaryConstraints(b.entries[id], bc)
}

// Reconcile merges any pending boundary constraints for id into cur and clears the pending entry.
// It returns true when cur changed and should be persisted back to the hub.
func (b *PendingBoundaryBook) Reconcile(id string, cur **proto.BoundaryConstraints) bool {
	if b == nil || id == "" {
		return false
	}
	pending, ok := b.entries[id]
	if !ok {
		return false
	}
	delete(b.entries, id)
	if !pending.Active() {
		return false
	}
	merged := proto.MergeBoundaryConstraints(*cur, pending)
	if merged.Equal(*cur) {
		return false
	}
	*cur = merged
	return true
}

// BashCommandFromInput parses the top-level "command" field from a Bash hook tool_input payload.
func BashCommandFromInput(input json.RawMessage) (string, bool) {
	var c struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &c) != nil {
		return "", false
	}
	return c.Command, true
}

// BoundaryDenyPayload formats the hookSpecificOutput JSON response for a PreToolUse or
// PermissionRequest boundary constraint denial.
func BoundaryDenyPayload(hookEvent, reason string) any {
	if hookEvent == "PermissionRequest" {
		return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": map[string]any{"behavior": "deny", "message": reason}}}
	}
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}}
}

// WatchAgent cancels the returned context once gone reports the watched process missing twice in a row.
func WatchAgent(ctx context.Context, pid int, start string, interval time.Duration, gone func(int, string) bool) (context.Context, func()) {
	if pid <= 0 || gone(pid, start) {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(interval)
		defer t.Stop()
		misses := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if !gone(pid, start) {
				misses = 0
				continue
			}
			if misses++; misses >= 2 {
				cancel()
				return
			}
		}
	}()
	return ctx, func() { cancel(); <-exited }
}

// OnePasswordReadTools lists read-only 1Password metadata tools allowed quietly for verified Agent sessions.
var OnePasswordReadTools = []string{"onepassword_vaults", "onepassword_search", "onepassword_item"}

// RuntimeBoundaryResolution converts a denied taskboundary evaluation into a runtime proto.Resolution.
func RuntimeBoundaryResolution(denied bool, reason string) (proto.Resolution, bool) {
	if !denied {
		return proto.Resolution{}, false
	}
	return proto.Resolution{Allow: proto.Bool(false), Reason: "boundary_constraint", Message: reason}, true
}

// StartResultSession extracts the started session from a session.start result when resultErr is nil.
func StartResultSession(result any, resultErr error) *proto.Session {
	if resultErr != nil {
		return nil
	}
	if out, ok := result.(map[string]any); ok {
		if sess, ok := out["session"].(*proto.Session); ok {
			return sess
		}
	}
	return nil
}

// AgyPlanModeAllowed checks whether mode is a valid non-plan ExitPlanMode target mode.
func AgyPlanModeAllowed(id, mode string, validModes []string, isGuest, inboxOrigin bool) bool {
	if id == "" || mode == "" || mode == proto.ModePlan {
		return false
	}
	valid := false
	for _, m := range validModes {
		if m == mode {
			valid = true
			break
		}
	}
	if !valid || isGuest {
		return false
	}
	return !inboxOrigin || (mode != "auto" && mode != proto.ModePlan)
}

// AgyPlanApprovedTransition checks whether applied matches requested (or an authorized auto->bypass fallback).
func AgyPlanApprovedTransition(requested, applied string, isGuest, inboxOrigin bool) (ok, degraded bool) {
	switch {
	case applied == requested:
		return true, false
	case requested == "auto" && applied == proto.ModeBypass:
		if isGuest || inboxOrigin {
			return false, false
		}
		return true, true
	default:
		return false, false
	}
}

// RuntimeReadonlyResolution converts a readonly verdict into a runtime proto.Resolution.
func RuntimeReadonlyResolution(ctx context.Context, isPlan, allowed bool, code, subject string) proto.Resolution {
	if isPlan {
		return proto.Resolution{Allow: proto.Bool(false), Reason: "gate_rule", Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly.deny_plan_mode", i18n.Args{"subject": "ExitPlanMode"})}
	}
	if allowed {
		return proto.Resolution{Allow: proto.Bool(true)}
	}
	return proto.Resolution{Allow: proto.Bool(false), Reason: "gate_rule", Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly."+code, i18n.Args{"subject": subject})}
}
