package agy

import (
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Token/context-window resolution for Antigravity transcript rows (#12540).
// The root keeps the transcript-index rules, list pass and Node state; this
// file holds the session orchestration that combines them.

// UsageMetaDeps is the alias of the node-local port the usage metadata
// orchestration needs.
type UsageMetaDeps = usageMetaDeps

type usageMetaDeps struct {
	// Window is the transcript-index context-window rule.
	Window func(l *proto.ManagedLauncher, model string, recorded, used int, catalogLookup func(string) int, fallbacks ...string) int
	// ManagedLauncher resolves the session's managed launcher row.
	ManagedLauncher func(sessionID, launcher string) (proto.ManagedLauncher, bool)
	// StateModel reads the launcher state's model for a session.
	StateModel func(sessionID string) string
	// FallbackModels builds opaque-model fallback ids for the transcript index.
	FallbackModels func(model, transcriptModel, requested string) []string
	// CatalogLookup reads the recorded model-window cache.
	CatalogLookup func(model string) int

	// MetaForList returns the list-pass-cached transcript usage for a conversation.
	MetaForList func(conversation string) (agytranscript.AgyTranscriptUsage, bool)
	// SetBreakdown installs the transcript's context breakdown.
	SetBreakdown func(s *proto.Session, stats transcript.ContextStats)
	// FillDerived fills derived breakdown fields after an exact or known-usage match.
	FillDerived func(s *proto.Session, bd *proto.ContextBreakdown)
}

// UsageMetaContextWindowFor resolves the context window for a session row,
// preferring an explicitly recorded window.
func UsageMetaContextWindowFor(d UsageMetaDeps, s *proto.Session, transcriptModel string, recorded, used int) int {
	if recorded > 0 {
		return recorded
	}
	var lPtr *proto.ManagedLauncher
	var fallbacks []string
	if s != nil {
		if l, ok := d.ManagedLauncher(s.SessionID, s.Launcher); ok {
			lPtr = &l
		}
		var requested string
		if s.RequestedModel != nil && *s.RequestedModel != "" {
			requested = *s.RequestedModel
		} else {
			requested = d.StateModel(s.SessionID)
		}
		fallbacks = d.FallbackModels(s.Model, transcriptModel, requested)
	}
	return d.Window(lPtr, transcriptModel, recorded, used, d.CatalogLookup, fallbacks...)
}

// UsageMetaResolveContextIn fills missing context metadata for a session row
// from its transcript usage, using the list-pass cache bound in d.
func UsageMetaResolveContextIn(d UsageMetaDeps, s *proto.Session, conversation string) {
	if s.ContextTokens > 0 && s.ContextWindow <= 0 {
		s.ContextWindow = proto.Tokens32(UsageMetaContextWindowFor(d, s, s.Model, 0, int(s.ContextTokens)))
	}
	if s.UpdatedAt.IsZero() && conversation != "" {
		if u, ok := d.MetaForList(conversation); ok && !u.ModTime().IsZero() {
			s.UpdatedAt = u.ModTime()
		}
	}
	if bd := s.ContextBreakdown(); bd != nil && (bd.Source == proto.ContextBreakdownExact || s.ContextTokens > 0) {
		d.FillDerived(s, bd)
		return
	}
	s.SetContextBreakdown(nil)
	if s.ContextTokens <= 0 {
		return
	}
	// The companion may have filtered out a rewound tail that is still on disk. Pair the
	// local category weights with companion counts only when their observed usage agrees.
	if u, ok := d.MetaForList(conversation); ok && proto.Tokens32(u.ContextTokens()) == s.ContextTokens &&
		(s.OutputTokensValue() == 0 || int32(u.OutputTokens()) == s.OutputTokensValue()) {
		d.SetBreakdown(s, u.ContextStats())
	}
}
