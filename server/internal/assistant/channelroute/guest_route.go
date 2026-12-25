package channelroute

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// GuestOccupant is one route key's current topic ownership. Fields stay unexported because this application-layer
// helper must not add exported-field records; callers read the narrow predicates the admission decision needs.
type GuestOccupant struct {
	key        string
	topicID    assistantwire.ChannelTopicID
	generation uint64
	sessionID  string
	machineID  string
	boundAt    time.Time
	known      bool
	active     bool
}

// NewGuestOccupant builds an occupant snapshot for callers and tests that already have the binding facts.
func NewGuestOccupant(key string, topicID assistantwire.ChannelTopicID, generation uint64, sessionID, machineID string, boundAt time.Time, known, active bool) GuestOccupant {
	return GuestOccupant{
		key: key, topicID: topicID, generation: generation, sessionID: sessionID, machineID: machineID,
		boundAt: boundAt, known: known, active: active,
	}
}

// Key returns the resolved route key this occupant describes.
func (o GuestOccupant) Key() string { return o.key }

// TopicID returns the topic bound to the key, or "".
func (o GuestOccupant) TopicID() assistantwire.ChannelTopicID { return o.topicID }

// Generation returns the bound topic generation.
func (o GuestOccupant) Generation() uint64 { return o.generation }

// Known reports whether the key resolves to an existing topic entity.
func (o GuestOccupant) Known() bool { return o.known }

// Active reports whether the binding is inside its idle TTL.
func (o GuestOccupant) Active() bool { return o.active }

// SessionID returns the bound conversation session.
func (o GuestOccupant) SessionID() string { return o.sessionID }

// MachineID returns the machine owning the bound session.
func (o GuestOccupant) MachineID() string { return o.machineID }

// GuestThreadSnapshot is the read-only ownership state captured before the out-of-lock liveness check.
type GuestThreadSnapshot struct {
	loaded     bool
	primary    string
	generation uint64
	owners     []GuestOccupant
}

// NewGuestThreadSnapshot builds an admission snapshot.
func NewGuestThreadSnapshot(loaded bool, primary string, generation uint64, owners []GuestOccupant) GuestThreadSnapshot {
	return GuestThreadSnapshot{loaded: loaded, primary: primary, generation: generation, owners: owners}
}

// Loaded reports whether channel state was available.
func (s GuestThreadSnapshot) Loaded() bool { return s.loaded }

// Primary returns the resolved primary route key.
func (s GuestThreadSnapshot) Primary() string { return s.primary }

// Generation returns the channel bindings generation observed in the snapshot.
func (s GuestThreadSnapshot) Generation() uint64 { return s.generation }

// Owners returns the primary and alias occupants.
func (s GuestThreadSnapshot) Owners() []GuestOccupant { return s.owners }

// GuestOccupants reads the primary and alias keys of keys without mutating state. Route fallback rules are applied
// exactly as the admission writer applies them, so the inspected keys are the ones a later commit would touch.
func GuestOccupants(b *assistantwire.ChannelTopics, keys Keys, now time.Time, ttl time.Duration) []GuestOccupant {
	resolved := ResolveRouteKeys(b, keys, now, ttl)
	seen := map[string]bool{}
	var occupants []GuestOccupant
	for _, key := range []string{resolved.Primary(), resolved.Alias()} {
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		occupant := GuestOccupant{key: key}
		if b != nil {
			if id := b.Aliases[key]; id != "" {
				if topic, ok := b.Entities[id]; ok {
					occupant.known = true
					occupant.topicID = id
					occupant.generation = topic.Generation
					occupant.sessionID = string(topic.Binding.SessionID)
					occupant.machineID = string(topic.Binding.MachineID)
					occupant.boundAt = topic.Binding.At
					occupant.active = BindingActive(topic.Binding, now, ttl)
				}
			}
		}
		occupants = append(occupants, occupant)
	}
	return occupants
}

// GuestOwnershipChanged reports whether any inspected key changed identity or binding between the snapshot and the
// current state, including a key that gained an owner or lost one. A write must not proceed on a stale decision.
func GuestOwnershipChanged(snapshot, current []GuestOccupant) bool {
	before := make(map[string]GuestOccupant, len(snapshot))
	for _, occupant := range snapshot {
		before[occupant.key] = occupant
	}
	after := make(map[string]GuestOccupant, len(current))
	for _, occupant := range current {
		after[occupant.key] = occupant
	}
	if len(before) != len(after) {
		return true
	}
	for key, old := range before {
		now, ok := after[key]
		if !ok || old.known != now.known || old.topicID != now.topicID || old.generation != now.generation ||
			old.sessionID != now.sessionID || old.machineID != now.machineID || old.active != now.active ||
			!old.boundAt.Equal(now.boundAt) {
			return true
		}
	}
	return false
}
