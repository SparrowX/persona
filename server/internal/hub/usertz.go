package hub

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The user's time zone is part of the assistant's settings (the phone reports it to the assistant, which reports it
// in its profile, assistant_profile.go): the hub reads times in it.

// userLocation is the user's time zone for the hub's quiet hours: that of the default manager as last read. It never
// waits for the database, since a push that says the database is down asks it too. Before any manager was read it is the
// built-in one's, and with none reported the hub's own zone, so quiet hours are kept either way.
func (h *Hub) userLocation() *time.Location {
	return h.userLocationOf(cmp.Or(h.lastDefaultOwner(), assistantwire.AssistantID))
}

// userLocationOf is manager id's user time zone, using the built-in profile until it reports one. An empty or
// invalid zone keeps the existing fallback to the hub's zone.
func (h *Hub) userLocationOf(id string) *time.Location {
	if tz := h.assistantProfileOf(id).Timezone; tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}
