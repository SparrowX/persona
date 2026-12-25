package taskapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerAuthoredDecisionText is the hub-side backstop against non-owner inputs settling a
// pending decision. The node's promptSource already whitelists genuine user input on the
// hook path (which carries no text), but an older node still reports a side conversation as
// "user", and the hub's own user_spoke path can carry text with provenance. Anything wrapped
// as a side conversation, carrying a message-source/relay/injection envelope, or otherwise
// attributed to an automated source is not the owner answering the ask. A user-pasted block
// protected by ProtectUserMessage has no inferred source and still counts as the owner's
// words: UserAuthoredContext is checked first, because its author=user wrapper leaves raw
// markers (including the side-conversation template) intact.
func OwnerAuthoredDecisionText(text string) bool {
	return ownerAuthoredDecisionText(text, false)
}

// OwnerAuthoredDecisionTextAttested is the same gate for an input the hub authenticated as
// the owner's own app send (Sender=person on session.user_spoke, which arrives before the
// paste guard wraps a quoted template). Authentication exempts only the *source inference*
// for a system-shaped body: the owner may paste a forwarded-event envelope or a wake header.
// Content that is never an answer to a decision still counts as non-reply even when typed by
// the owner ("/compact"), and a side-conversation wrapper is another conversation's send.
func OwnerAuthoredDecisionTextAttested(text string) bool {
	return ownerAuthoredDecisionText(text, true)
}

func ownerAuthoredDecisionText(text string, attested bool) bool {
	if text == "" {
		return true // hook events carry no prompt text; prompt_source is their gate
	}
	if words := strings.Fields(text); len(words) > 0 && strings.EqualFold(words[0], "/compact") {
		return false // context maintenance does not answer an owner decision
	}
	// A protected paste is the owner's words even when it quotes a machine template: the
	// other classifiers (ParseInjected, ItemSource, ProtectUserMessage itself) honor the same
	// exception, so the raw-text side-conversation regex must not override it.
	if prompts.UserAuthoredContext(text) {
		return true
	}
	if prompts.IsSideConversation(text) {
		return false
	}
	// Explicit delivery envelopes name another route regardless of who typed the body.
	if prompts.ParseRelaySource(text) != nil || prompts.ParseInjected(text) != nil {
		return false
	}
	// An authenticated send may quote a system-shaped template that ItemSource only guesses at
	// from its fixed wording; the hub identity, not the body marker, proves the sender. This
	// exemption is narrow: /compact and the explicit envelopes above still fail, and any source
	// persisted in the transcript/block below is still honored.
	if attested && prompts.AutomatedDeliverySource(text) != nil {
		return true
	}
	// ItemSource maps injected text that carries a MessageSource kind and, for older messages
	// without metadata, the manager's own automated notices (forwarded Inbox events, wait-until
	// and PR-event wakes). Plain scheduled follow-ups, inbox/lost-tasks/ask_later notices and the
	// <persona-wake>/<persona-inbox> forms still have no source, so reject them explicitly.
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: text}); src != nil && src.Kind != "" {
		return false
	}
	return true
}
