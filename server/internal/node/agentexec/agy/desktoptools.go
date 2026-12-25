package agy

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
)

// DesktopToolConn is the subset of a node runtime connection the Desktop
// authorization checks call. The node adapter wraps its concrete connection;
// the library never names the root runtimeConn type.
type desktopToolConn interface {
	Generation() uint64
	SupportsVerifySession() bool
	SupportsResolveCall() bool
	HasPeer() bool
	PeerCall(ctx context.Context, method string, params any, out any) error
}

// DesktopToolConn is the exported alias for the connection port.
type DesktopToolConn = desktopToolConn

// DesktopToolRequest is the narrow request shape the authorization core reads.
type desktopToolRequest struct {
	Name              string
	Args              json.RawMessage
	MCPConversationID string
}

// DesktopToolRequest is the exported alias for the request shape.
type DesktopToolRequest = desktopToolRequest

// DesktopToolLineage is the process-lineage verdict detectAgyDesktopLineage
// reached on the node side.
type desktopToolLineage struct {
	Line       []int
	Conn       DesktopToolConn
	RuntimeIdx int
	IsDesktop  bool
}

// DesktopToolLineage is the exported alias for the lineage verdict.
type DesktopToolLineage = desktopToolLineage

// DesktopToolAuth is the authorization result. The node adapter maps it onto
// its root desktopCallAuth record, whose unexported fields the white-box tests
// read.
type desktopToolAuth struct {
	IsDesktop  bool
	SessionID  string
	Tier       string
	Reason     string
	RefusalMsg string
}

// DesktopToolAuth is the exported alias for the authorization result.
type DesktopToolAuth = desktopToolAuth

// DesktopToolDeps supplies node-local registry, environment, session and
// message helpers. Every field is bound by the node shim; no root state moves.
type desktopToolDeps struct {
	// RuntimesAvailable reports whether the node has a runtime registry.
	RuntimesAvailable bool

	// Timeouts are read live so root tests can shorten the waits.
	VerifyTimeout  func() time.Duration
	ResolveTimeout func() time.Duration
	OwnWaitTimeout func() time.Duration
	PublishTimeout func() time.Duration
	Now            func() time.Time

	EnvOfPID        func(pid int) map[string]string
	ConversationEnv string
	EnvSessionID    func(env map[string]string) string

	CanonicalCandidate func(conn DesktopToolConn, rawOrID string) string

	OwnsLive      func(conn DesktopToolConn, sessionID string) bool
	OwnsLiveAtGen func(conn DesktopToolConn, sessionID string, gen uint64) bool
	PublishDone   func() <-chan struct{}
	IsAssistant   func(sessionID string) bool
	RuntimeAssist func(sessionID string) bool

	// ResolveCandidate forwards the pure runtimeextras candidate state machine;
	// the node keeps that package import.
	ResolveCandidate func(runtimeIdx int, transport, envRaw, envSID, metaRaw string, sawAnyEnv, supportsResolve bool,
		canon func(string) string, resolveCall func(kind string) (string, uint64, bool),
	) (candidate, tier, failReason string, resolvedGen uint64, resolvedViaCall bool)
	ResolveCallParams func(kind, toolName string, args json.RawMessage) any

	AllowedTool    func(tool string) bool
	DisallowedMsg  func(tool string) string
	OfflineMsg     func(tool string) string
	UnavailableMsg func(tool string) string
	LogDecision    func(sessionID, tool, transport, tier, outcome string)
}

// DesktopToolDeps is the exported alias for the dependency port.
type DesktopToolDeps = desktopToolDeps

type desktopVerifyReply struct {
	Active    bool   `json:"active"`
	SessionID string `json:"session_id"`
}

type desktopResolveReply struct {
	SessionID string `json:"session_id"`
	Matches   int    `json:"matches"`
}

// DesktopToolWaitOwnership polls the runtime registry until the connection
// owns sessionID, bounded by OwnWaitTimeout.
func DesktopToolWaitOwnership(d DesktopToolDeps, ctx context.Context, conn DesktopToolConn, sessionID string) bool {
	if conn == nil || sessionID == "" {
		return false
	}
	if d.OwnsLive(conn, sessionID) {
		return true
	}
	deadline := d.Now().Add(d.OwnWaitTimeout())
	for d.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return d.OwnsLive(conn, sessionID)
		case <-time.After(5 * time.Millisecond):
		}
		if d.OwnsLive(conn, sessionID) {
			return true
		}
	}
	return d.OwnsLive(conn, sessionID)
}

// DesktopToolSyncPublished waits briefly for a session-list publish kick.
func DesktopToolSyncPublished(d DesktopToolDeps, ctx context.Context) {
	done := d.PublishDone()
	if done == nil {
		return
	}
	timer := time.NewTimer(d.PublishTimeout())
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

// DesktopToolConfirmLiveAtGen rechecks ownership at the connection generation,
// publishing sessions once when the session was not already owned.
func DesktopToolConfirmLiveAtGen(d DesktopToolDeps, ctx context.Context, conn DesktopToolConn, sid string, gen uint64, wasOwned bool) bool {
	if !DesktopToolWaitOwnership(d, ctx, conn, sid) || !d.OwnsLiveAtGen(conn, sid, gen) {
		return false
	}
	if !wasOwned {
		DesktopToolSyncPublished(d, ctx)
	}
	return d.OwnsLiveAtGen(conn, sid, gen)
}

// DesktopToolVerifySession asks the runtime to verify the session is active and
// then reconfirms registry ownership at the same generation.
func DesktopToolVerifySession(d DesktopToolDeps, ctx context.Context, conn DesktopToolConn, sessionID string) (string, bool) {
	if !d.RuntimesAvailable || conn == nil || sessionID == "" {
		return "", false
	}
	gen := conn.Generation()
	wasOwned := d.OwnsLiveAtGen(conn, sessionID, gen)
	if !conn.SupportsVerifySession() || !conn.HasPeer() {
		return sessionID, wasOwned
	}
	callCtx, cancel := context.WithTimeout(ctx, d.VerifyTimeout())
	defer cancel()
	var reply desktopVerifyReply
	if err := conn.PeerCall(callCtx, "session.verify", desktopVerifyParams{SessionID: sessionID}, &reply); err != nil || !reply.Active || conn.Generation() != gen {
		return "", false
	}
	resolved := strings.TrimSpace(reply.SessionID)
	if resolved == "" {
		resolved = sessionID
	}
	if !DesktopToolConfirmLiveAtGen(d, ctx, conn, resolved, gen, wasOwned) {
		return "", false
	}
	return resolved, true
}

// desktopVerifyParams is the typed session.verify payload; it marshals exactly
// like the root map it replaced.
type desktopVerifyParams struct {
	SessionID string `json:"session_id"`
}

// DesktopToolResolveCall asks the runtime to resolve the call to one live
// session and reconfirms ownership at the returned generation.
func DesktopToolResolveCall(d DesktopToolDeps, ctx context.Context, conn DesktopToolConn, kind, toolName string, args json.RawMessage) (string, uint64, bool) {
	if !d.RuntimesAvailable || conn == nil || !conn.HasPeer() || !conn.SupportsResolveCall() {
		return "", 0, false
	}
	params := d.ResolveCallParams(kind, toolName, args)
	gen := conn.Generation()
	callCtx, cancel := context.WithTimeout(ctx, d.ResolveTimeout())
	defer cancel()
	var reply desktopResolveReply
	if err := conn.PeerCall(callCtx, "session.resolve_call", params, &reply); err != nil {
		return "", 0, false
	}
	sid := strings.TrimSpace(reply.SessionID)
	if reply.Matches != 1 || sid == "" || conn.Generation() != gen {
		return "", 0, false
	}
	if !DesktopToolConfirmLiveAtGen(d, ctx, conn, sid, gen, d.OwnsLiveAtGen(conn, sid, gen)) {
		return "", 0, false
	}
	return sid, gen, true
}

// DesktopToolAuthorize checks whether process lineage belongs to an Antigravity
// Desktop conversation and, if so, enforces the Desktop allowlist and resolves a
// verified live session fail-closed.
func DesktopToolAuthorize(d DesktopToolDeps, ctx context.Context, lineage DesktopToolLineage, req DesktopToolRequest, claimed, transport string) DesktopToolAuth {
	h := lineage.Conn
	runtimeIdx := lineage.RuntimeIdx
	if !lineage.IsDesktop {
		return DesktopToolAuth{}
	}
	tool := compat.MCPToolIdentity(req.Name)
	if tool != "" && !d.AllowedTool(tool) {
		d.LogDecision("", tool, transport, "", "tool_not_allowed")
		return DesktopToolAuth{IsDesktop: true, Reason: "tool_not_allowed", RefusalMsg: d.DisallowedMsg(tool)}
	}
	if h == nil {
		d.LogDecision("", tool, transport, "", "companion_offline")
		return DesktopToolAuth{IsDesktop: true, Reason: "companion_offline", RefusalMsg: d.OfflineMsg(tool)}
	}

	sawAnyEnv := false
	envRaw := ""
	envSID := ""
	for i := runtimeIdx - 1; i >= 0; i-- {
		env := d.EnvOfPID(lineage.Line[i])
		if len(env) == 0 {
			continue
		}
		sawAnyEnv = true
		if raw := strings.TrimSpace(env[d.ConversationEnv]); raw != "" {
			envRaw = raw
			break
		}
		if sid := d.EnvSessionID(env); sid != "" {
			envSID = sid
			break
		}
	}

	candidate, tier, failReason, resolvedGen, resolvedViaCall := d.ResolveCandidate(
		runtimeIdx, transport, envRaw, envSID, req.MCPConversationID, sawAnyEnv, h.SupportsResolveCall(),
		func(raw string) string { return d.CanonicalCandidate(h, raw) },
		func(kind string) (string, uint64, bool) {
			var args json.RawMessage
			if kind == "mcp" {
				args = req.Args
			}
			return DesktopToolResolveCall(d, ctx, h, kind, tool, args)
		},
	)
	fail := func(reason string) DesktopToolAuth {
		d.LogDecision(candidate, tool, transport, tier, reason)
		return DesktopToolAuth{IsDesktop: true, Tier: tier, Reason: reason, RefusalMsg: d.UnavailableMsg(tool)}
	}
	if failReason != "" {
		return fail(failReason)
	}

	if candidate == "" {
		return fail("session_inactive_or_ambiguous")
	}
	if claimed != "" && claimed != candidate {
		return fail("cross_session_spoof")
	}
	if d.IsAssistant(candidate) || d.RuntimeAssist(candidate) {
		return fail("session_inactive_or_ambiguous")
	}

	if !resolvedViaCall {
		verified, ok := DesktopToolVerifySession(d, ctx, h, candidate)
		if !ok {
			return fail("session_inactive_or_ambiguous")
		}
		candidate = verified
		if claimed != "" && claimed != candidate {
			return fail("cross_session_spoof")
		}
	} else if !d.OwnsLiveAtGen(h, candidate, resolvedGen) {
		return fail("session_inactive_or_ambiguous")
	}

	d.LogDecision(candidate, tool, transport, tier, "allowed")
	return DesktopToolAuth{
		IsDesktop: true,
		SessionID: candidate,
		Tier:      tier,
		Reason:    "allowed",
	}
}
