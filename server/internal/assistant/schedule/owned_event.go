package schedule

// A registered slot or a manual grant does not permit event-driven execution.
// This inspection checks only immutable authority. Dispatch must re-read it and
// verify current node capability before starting an approved program.
func (c *Component) grantedOwnedEvent(t Task) string {
	if !t.owned() || !t.Enabled || !t.scriptMode() || t.Script == nil || t.Script.Approval == nil || t.Script.Approval.ApprovedAt.IsZero() || t.Script.Approval.CardID == "" || t.Script.EventSource == "" {
		return ""
	}
	o := t.Owner
	if o.EventsFrom.IsZero() || o.Module == "" || o.Slot == "" || t.ID != ownedTaskID(o.Module, o.Key) || t.Script.Generation != o.Generation || t.Script.Owner != o.Key || t.Script.Consumer != o.Module+"/"+o.Slot {
		return ""
	}
	scope, ok := c.scriptScopeFor(t)
	if !ok {
		return ""
	}
	// Validation normalizes a definition. Do not mutate shared task storage on read.
	spec := *t.Script
	t.Script = &spec
	if err := checkScriptTask(&t); err != nil {
		return ""
	}
	grant, ok := parseScriptGrant(t.Script.Approval.Digest)
	if !ok || !grant.matches(scope) {
		return ""
	}
	return scope.EventSource
}
