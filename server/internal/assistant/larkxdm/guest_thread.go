package larkxdm

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
)

// GuestThreadSnapshot is the read-only route ownership state inspected before a guest binds. The root adapter fills
// it under the channel lock; the cross-device liveness check runs after the lock is released.
type GuestThreadSnapshot = channelroute.GuestThreadSnapshot

// GuestThreadInspect reads the guest anchor's current route keys and owners without writing.
type GuestThreadInspect func(chatID, rootID string) GuestThreadSnapshot

// GuestThreadCommit re-checks the snapshot under the channel lock and performs the single route write.
type GuestThreadCommit func(snapshot GuestThreadSnapshot, machine, session string) bool

// BindGuardedThread attaches a full-session guest conversation to the owner route without merging two independently
// owned topics. It inspects both route keys first, checks foreign owners outside the lock, and only then commits, which
// must re-verify ownership and generation before persisting.
func BindGuardedThread(ctx context.Context, host Host, inspect GuestThreadInspect, commit GuestThreadCommit, chatID, rootID, machine, session string) bool {
	snapshot := inspect(chatID, rootID)
	if !snapshot.Loaded() || snapshot.Primary() == "" {
		return false
	}
	for _, owner := range snapshot.Owners() {
		if owner.Active() && owner.SessionID() != "" && owner.SessionID() != session &&
			host.SessionReusable(ctx, owner.MachineID(), owner.SessionID()) {
			return false
		}
	}
	return commit(snapshot, machine, session)
}
