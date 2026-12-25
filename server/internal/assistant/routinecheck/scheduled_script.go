package routinecheck

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// ErrScheduledScriptUnavailable reports that the target node has not announced
// bounded scheduled.script support (for example, an older or Windows node).
var ErrScheduledScriptUnavailable = errors.New("scheduled script execution is unavailable on this computer; update the node")

// ScheduledScriptCapable reports whether machine's connected node announced
// nodeproto.ScheduledScript. Missing or unreadable device state fails closed.
func ScheduledScriptCapable(machine string, devices any) bool {
	if strings.TrimSpace(machine) == "" {
		return false
	}
	nodes, ok := devices.(interface {
		NodeAnnounced(id, capability string) bool
	})
	return ok && nodes.NodeAnnounced(machine, nodeproto.ScheduledScript)
}

// RequireScheduledScriptCapability checks nodeproto.ScheduledScript before
// authorizing or dispatching a Mode="script" scheduled task.
func RequireScheduledScriptCapability(machine string, devices any) error {
	if !ScheduledScriptCapable(machine, devices) {
		return ErrScheduledScriptUnavailable
	}
	return nil
}
