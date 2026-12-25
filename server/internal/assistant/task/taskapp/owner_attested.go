package taskapp

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type ownerAttestedKey struct{}

// WithOwnerAttestedInput marks an input the hub authenticated as the owner's own app send.
// The hub emits session.user_spoke before SendParams adds its paste guard, so the identity
// arrives through the event context rather than the text.
func WithOwnerAttestedInput(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerAttestedKey{}, true)
}

// OwnerSpokeContext attaches the hub-authenticated owner identity for a session.user_spoke
// event. Sender=person is set only on the full-device owner route, for Agent and
// supervisor/direction conversations alike; older hubs omit Sender and keep text checks.
func OwnerSpokeContext(ctx context.Context, sender assistantwire.UserSpokeSender) context.Context {
	if sender == assistantwire.UserSpokeSenderPerson {
		return WithOwnerAttestedInput(ctx)
	}
	return ctx
}

// OwnerAttestedInput reports whether the context carries the hub's owner authentication.
func OwnerAttestedInput(ctx context.Context) bool {
	v, _ := ctx.Value(ownerAttestedKey{}).(bool)
	return v
}

// DecisionTextAllowed applies the decision-text gate for the context's sender identity.
// An attested send only exempts the source inference for a system-shaped body; the content
// rules (/compact, side-conversation and explicit relay/injection envelopes) still apply.
func DecisionTextAllowed(ctx context.Context, text string) bool {
	if OwnerAttestedInput(ctx) {
		return OwnerAuthoredDecisionTextAttested(text)
	}
	return OwnerAuthoredDecisionText(text)
}
