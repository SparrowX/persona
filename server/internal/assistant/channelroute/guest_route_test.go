package channelroute_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	guestChat = "oc_guest"
	guestRoot = "om_root"
	guestDKey = "v2:direct:" + guestChat
	guestTKey = guestChat + ":" + guestRoot
)

func guestKeys(t *testing.T) channelroute.Keys {
	t.Helper()
	return legacyRouting().Keys(channelroute.GuestThreadMessage(guestChat, guestRoot))
}

func activeGuestBinding(session string, now time.Time) *assistantwire.ChannelThreadBinding {
	return &assistantwire.ChannelThreadBinding{MachineID: wireids.MachineID("mac"), SessionID: wireids.SessionID(session), At: now}
}

func TestGuestOccupantsAreReadOnly(t *testing.T) {
	now := time.Now().UTC()
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"topic_a": {Generation: 3, Binding: *activeGuestBinding("sess_other", now)},
			"topic_b": {Generation: 2},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			guestDKey: "topic_a",
			guestTKey: "topic_b",
		},
	}
	keys := guestKeys(t)

	owners := channelroute.GuestOccupants(topics, keys, now, channelroute.ThreadsKeepFor)
	if len(owners) != 2 {
		t.Fatalf("owners = %+v, want primary and alias", owners)
	}
	byKey := map[string]channelroute.GuestOccupant{}
	for _, o := range owners {
		byKey[o.Key()] = o
	}
	if !byKey[guestDKey].Known() || byKey[guestDKey].TopicID() != "topic_a" ||
		!byKey[guestDKey].Active() || byKey[guestDKey].SessionID() != "sess_other" || byKey[guestDKey].Generation() != 3 {
		t.Fatalf("primary owner = %+v", byKey[guestDKey])
	}
	if !byKey[guestTKey].Known() || byKey[guestTKey].Active() {
		t.Fatalf("alias owner should be a known unbound entity, got %+v", byKey[guestTKey])
	}

	// The read must not create aliases or entities.
	if len(topics.Aliases) != 2 || len(topics.Entities) != 2 {
		t.Fatalf("GuestOccupants mutated topics: %+v", topics)
	}
}
