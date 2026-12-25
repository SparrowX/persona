package channelroute

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DirectMainFallbackKeys rewrites a legacy bare top-level direct message's unique per-message primary (chat:<message
// id>) to the stable DirectKey(chat) a full-session visitor pinned, but only when the message's own primary has no
// alias yet and the pin carries an active binding. It is read-only: the dynamic key stays unaliased, so every later
// top-level message resolves to the same pin without growing the alias budget. An absent, expired or reset pin leaves
// keys unchanged and the caller opens a fresh route.
func DirectMainFallbackKeys(b *assistantwire.ChannelTopics, keys Keys, now time.Time, ttl time.Duration) Keys {
	chatID := strings.TrimSpace(keys.directChat)
	if chatID == "" || b == nil {
		return keys
	}
	if strings.TrimSpace(keys.primary) != "" && b.Aliases[keys.primary] != "" {
		return keys
	}
	pin := DirectKey(chatID)
	id := b.Aliases[pin]
	if id == "" {
		return keys
	}
	topic, ok := b.Entities[id]
	if !ok || !BindingActive(topic.Binding, now, ttl) {
		return keys
	}
	keys.primary = pin
	return keys
}

// ResolveRouteKeys applies the guest main-window pin fallback and then the structured-key mismatch protection used at
// admission. Keeping both steps here leaves the root call site to a single pure call.
func ResolveRouteKeys(b *assistantwire.ChannelTopics, keys Keys, now time.Time, ttl time.Duration) Keys {
	return MatchingKeys(b, DirectMainFallbackKeys(b, keys, now, ttl))
}
