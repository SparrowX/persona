package exttools

import (
	"context"
	"slices"
	"sync"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SpaceCall is the host-derived caller evidence for one space-bound tool discovery or invocation. Every field is
// resolved by the assistant from the live session, node attestation and caller identity; no tool argument can set
// them. The extension manager's domain policy maps this onto the module's own authorization predicate.
type SpaceCall struct {
	assistant bool
	space     string
	known     bool
	guest     bool
	visitor   bool
	sessionID string
}

// NewSpaceCall builds trusted caller evidence from host-derived facts.
func NewSpaceCall(assistant bool, space string, known bool, sessionID string, guest, visitor bool) SpaceCall {
	return SpaceCall{
		assistant: assistant, space: space, known: known, sessionID: sessionID, guest: guest, visitor: visitor,
	}
}

// Assistant marks a Persona assistant conversation; coding Agents pass false.
func (c SpaceCall) Assistant() bool { return c.assistant }

// Space is the verified run space.
func (c SpaceCall) Space() string { return c.space }

// Known says the space was established by the host.
func (c SpaceCall) Known() bool { return c.known }

// Guest marks a temporary or limited caller.
func (c SpaceCall) Guest() bool { return c.guest }

// Visitor marks a visitor caller.
func (c SpaceCall) Visitor() bool { return c.visitor }

// SessionID is the verified conversation id.
func (c SpaceCall) SessionID() string { return c.sessionID }

// Offer is what one resolution of the manager's offers says about one extension tool. The zero Offer is an ordinary
// write tool that no isolated space admits.
type Offer struct {
	readOnly   bool
	spaceBound bool
	admits     func(context.Context, SpaceCall, SpaceBinding) bool
}

// NewOffer describes an offered tool. access is its manifest's (wire.MCPToolAccessRead reads, any other value may
// write). spaceBound says its extension contributes a space kind: such a tool is a space
// product, never offered in main or to coding Agents. admits decides whether the exact installation behind this
// offer is the live one a binding names, with its space grant and kind still active; nil admits no space.
func NewOffer(access string, spaceBound bool, admits func(context.Context, SpaceCall, SpaceBinding) bool) Offer {
	return Offer{readOnly: access == wire.MCPToolAccessRead, spaceBound: spaceBound, admits: admits}
}

// allowed is the space decision for an offered tool (SpaceCallAllowed has the rules).
func (o Offer) allowed(ctx context.Context, call SpaceCall, binding SpaceBinding) bool {
	if !call.assistant {
		return !o.spaceBound // coding Agents never receive a space product's tools
	}
	if !call.known {
		return false
	}
	if call.space == "" {
		return !o.spaceBound
	}
	if binding.Space() != "" && binding.Space() != call.space {
		return false
	}
	return binding.Valid() && o.admits != nil && o.admits(ctx, call, binding)
}

// Offers is one resolution of the extension tools the manager offers assistant conversations, by tool name.
type Offers map[string]Offer

// Access classifies name as ToolAccess does; known is false for a name that is not offered.
func (o Offers) Access(name string) (known, readOnly bool) {
	offer, known := o[name]
	return known, offer.readOnly
}

// OfferSource is the manager's view for a caller that asks about a whole tool list (internal/extmgr.Manager). A
// resolution walks the registry and rebuilds the assistant's own tool list, which reads settings from the database, so
// such a caller takes one snapshot and never asks the manager again for each tool.
type OfferSource interface {
	// ToolOffers resolves every offered tool once.
	ToolOffers() Offers
	// ToolAccessIn is ToolAccess with the offers taken from offers, which it calls only for a name no connector has.
	ToolAccessIn(offers func() Offers, name string) (known, readOnly bool)
}

// offerLookup takes one snapshot of owner's offers and answers names from it. An owner without snapshots (a partial
// fake) is asked by name and admits its tools to no isolated space; a nil or unrelated owner offers nothing.
func offerLookup(owner any) func(name string) (Offer, bool) {
	if source, ok := owner.(OfferSource); ok {
		offers := source.ToolOffers()
		return func(name string) (Offer, bool) {
			offer, ok := offers[name]
			return offer, ok
		}
	}
	offered := ownerOffered(owner)
	return func(name string) (Offer, bool) {
		return Offer{}, offered != nil && offered.ExtensionAssistantTool(name)
	}
}

// SpaceCallAllowed applies the same binding decision to discovery and direct invocation. Non-extension tools are not
// this boundary's concern. Ordinary extension tools keep their existing main-space behavior; a tool belonging to a
// space-kind extension is allowed only in the matching verified space and only to an assistant conversation. An
// unknown space fails closed for every assistant extension tool.
func SpaceCallAllowed(ctx context.Context, owner any, call SpaceCall, name string, binding SpaceBinding) bool {
	_, _, refuse := BeforeSpaceCall(ctx, owner, call, name, binding)
	return !refuse
}

// FilterSpaceTools removes extension tools the caller's space does not authorize. It is the discovery half of
// SpaceCallAllowed; direct calls run the same decision and the manager rechecks it atomically against the live offer.
// The whole list is decided on one snapshot of the offers.
func FilterSpaceTools(ctx context.Context, tools []proto.Tool, owner any, call SpaceCall, binding SpaceBinding) []proto.Tool {
	if owner == nil || len(tools) == 0 {
		return tools
	}
	lookup := offerLookup(owner)
	return slices.DeleteFunc(tools, func(t proto.Tool) bool {
		offer, offered := lookup(t.Name)
		return offered && !offer.allowed(ctx, call, binding)
	})
}

// BeforeSpaceCall is BeforeCall with verified space binding and unknown-space handling. extTool is true for every
// offered mcp_tools name so the root attaches connector context; refuse carries the model-facing denial.
func BeforeSpaceCall(ctx context.Context, owner any, call SpaceCall, name string, binding SpaceBinding) (extTool bool, result proto.ToolResult, refuse bool) {
	offer, extTool := offerLookup(owner)(name)
	if extTool && !offer.allowed(ctx, call, binding) {
		return true, NotOfferedResult(name), true
	}
	return extTool, proto.ToolResult{}, false
}

// listAccess is p for classifying a whole tool list: the offers are resolved at most once, when first needed.
func listAccess(p accessRegistry) accessRegistry {
	source, ok := p.(OfferSource)
	if !ok {
		return p
	}
	return snapshotAccess{source: source, offers: sync.OnceValue(source.ToolOffers)}
}

type snapshotAccess struct {
	source OfferSource
	offers func() Offers
}

func (a snapshotAccess) ToolAccess(name string) (known, readOnly bool) {
	return a.source.ToolAccessIn(a.offers, name)
}
