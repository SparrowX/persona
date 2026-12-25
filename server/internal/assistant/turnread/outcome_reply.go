package turnread

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// OutcomeReply is an agent's reply in its last turn's items as what the task came to reads it: Exchange's answer, except
// that a text which only leads into the tool calls after it ("Let me check what's left before deleting it:") is no reply
// (#25023); an earlier text of the turn that is not one still is. leadIn: one was passed over. Only the outcome reads
// replies so: the other readers of ReplyItem keep the turn's last text.
func OutcomeReply(items []proto.Item) (reply string, leadIn bool) {
	tools := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.CodexHeartbeatQuiet: // nothing to say (Quiet), whatever it wrote on the way
			return "", leadIn
		case it.Kind == proto.KindToolUse:
			tools = true
		case it.Kind == proto.KindText && it.Role == "assistant" && strings.TrimSpace(it.Text) != "":
			if tools && LeadsIn(it.Text) {
				leadIn = true
				continue
			}
			return ReplyText(it.Text, it.FullSize > 0), leadIn
		}
	}
	return "", leadIn
}

// LeadsIn: text ends as a line that introduces what comes next, with a colon (full-width too) or an ellipsis.
func LeadsIn(text string) bool {
	text = strings.TrimRight(strings.TrimSpace(text), "*_` ")
	for _, end := range []string{":", "：", "…", "..."} { // i18n-ignore: the ends an Agent's lead-in line may have, matched, never shown
		if strings.HasSuffix(text, end) {
			return true
		}
	}
	return false
}
