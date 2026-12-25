package turnread

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// hookClockSkew tolerates clock differences between the node's transcript timestamps and the time of a hook.
const hookClockSkew = 5 * time.Second

// OwnerPrompted judges, by a session's latest items, whose prompt a UserPromptSubmit hook at hookAt told of. The hook
// fires before its prompt is appended to the transcript, and a spooled one can arrive several turns later, so a line
// older than the hook (minus clock skew) belongs to another prompt and says nothing of this one. seen: a line since the
// hook was read; without one the caller goes by the node's word.
//
// Every line since the hook counts, as another session can write into the same turn, or into the same line of it (a
// batch of messages): one line of the owner's is their prompt, lines of others alone are not. A line is another's when
// it names its sender (From: a Claude session's message, another Agent's), whatever its words quote (#41246), or when it
// carries the provenance of a relay, a side conversation or a notice of Persona's. The owner's own protected paste of
// one of those stays theirs.
func OwnerPrompted(items []proto.Item, hookAt time.Time) (owner, seen bool) {
	_, last := SplitLastTurn(items)
	for _, it := range last {
		if it.Role != "user" || it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "" || it.TS.Before(hookAt.Add(-hookClockSkew)) {
			continue
		}
		seen = true
		if it.From == "" && ownWords(it) {
			return true, true
		}
	}
	return false, seen
}

// ownWords: a line with no sender named carries no other provenance than the owner's.
func ownWords(it proto.Item) bool {
	if prompts.UserAuthoredContext(it.Text) {
		return true
	}
	if src := prompts.ItemSource(it); src != nil && src.Kind != "" {
		return false
	}
	return !prompts.IsSideConversation(it.Text) && prompts.ParseInjected(it.Text) == nil && prompts.ParseRelaySource(it.Text) == nil
}
