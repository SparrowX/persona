package assistant

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Wave 12-2 write-boundary policy decisions and root spellings. The node root
// keeps its policy store, runtime/proc orchestration and map locks; these
// node-free rules sit behind the W122Boundary* ports.

// W122BoundaryReason is the RPC reason code on every write-boundary refusal.
const W122BoundaryReason = "write_boundary"

// W122BoundaryProtectedHook reports whether a hook context is protected or
// carries a write-boundary vouch.
func W122BoundaryProtectedHook(ctx context.Context) bool {
	return hooks.ProtectedOrVouched(ctx)
}

// W122BoundaryWithVouched marks a context as carrying a write-boundary vouch.
func W122BoundaryWithVouched(ctx context.Context) context.Context {
	return hooks.WithWriteBoundaryVouched(ctx)
}

// W122BoundaryUnknownPolicyReason is the localized reason for an unknown
// write-boundary policy.
func W122BoundaryUnknownPolicyReason(ctx context.Context) string {
	return i18n.T(i18n.From(ctx), "node-write-boundary.policy_unknown")
}

// W122BoundaryRoots assembles the writable roots for a main conversation: the
// assistant directory, the configured roots, the cwd memory dirs.
func W122BoundaryRoots(assistantDir string, cfg proto.AssistantWriteBoundary, cwd, memoryDir string) []string {
	roots := append([]string{assistantDir}, cfg.WritableRoots...)
	if cwd != "" {
		roots = append(roots, memoryDir, filepath.Join(cwd, "memory"))
	}
	return roots
}

// W122BoundaryLaunchPolicyDeps reads the verified launch policy snapshot.
type W122BoundaryLaunchPolicyDeps interface {
	W122BoundaryLaunchPolicy(ctx context.Context) (proto.AssistantWriteBoundary, bool, bool)
}

// W122BoundaryLaunchPolicyCurrent gates the launch boundary to a main,
// non-Inbox conversation; all other executions get a known zero policy.
func W122BoundaryLaunchPolicyCurrent(d W122BoundaryLaunchPolicyDeps, ctx context.Context, isMain, inbox bool) (policy proto.AssistantWriteBoundary, known, current bool) {
	if !isMain || inbox {
		return proto.AssistantWriteBoundary{}, true, true
	}
	return d.W122BoundaryLaunchPolicy(ctx)
}

// W122BoundaryLaunchKeeper is the minimal policy-store surface keepLaunch needs.
type W122BoundaryLaunchKeeper interface {
	Keep(string, proto.AssistantWriteBoundary)
}

// W122BoundaryKeepLaunch records a process's launch boundary for Claude and
// Codex processes only.
func W122BoundaryKeepLaunch(store W122BoundaryLaunchKeeper, id, agent string, policy proto.AssistantWriteBoundary) {
	if agent == "claude" || agent == "codex" {
		store.Keep(id, policy)
	}
}

// W122BoundarySnapshot is the portable projection of the policy snapshot the
// Codex root validation reads.
type W122BoundarySnapshot struct {
	cfg        proto.AssistantWriteBoundary
	known      bool
	invalid    bool
	generation int64
	verified   bool
}

// NewW122BoundarySnapshot builds a snapshot projection.
func NewW122BoundarySnapshot(cfg proto.AssistantWriteBoundary, known, invalid bool, generation int64, verified bool) W122BoundarySnapshot {
	return W122BoundarySnapshot{cfg: cfg, known: known, invalid: invalid, generation: generation, verified: verified}
}

// Config returns the boundary configuration.
func (s W122BoundarySnapshot) Config() proto.AssistantWriteBoundary { return s.cfg }

// Known reports whether the policy was verified.
func (s W122BoundarySnapshot) Known() bool { return s.known }

// Invalid reports whether the snapshot is invalid.
func (s W122BoundarySnapshot) Invalid() bool { return s.invalid }

// Generation returns the policy generation.
func (s W122BoundarySnapshot) Generation() int64 { return s.generation }

// Verified reports whether the policy was verified for the launch profile.
func (s W122BoundarySnapshot) Verified() bool { return s.verified }

// W122BoundaryCodexRootsDeps provides the snapshot, root spelling and refusal
// construction for Codex boundary validation.
type W122BoundaryCodexRootsDeps interface {
	W122BoundarySnapshot(ctx context.Context) W122BoundarySnapshot
	W122BoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string
	W122BoundaryHome() string
	W122BoundaryRefusal(code, message string) error
}

// W122BoundaryCodexRoots resolves the validated sandbox roots for a Codex
// main conversation, including the unverified launch fallback and the
// invalid-policy fail closed rule.
func W122BoundaryCodexRoots(d W122BoundaryCodexRootsDeps, ctx context.Context, isMain bool, cwd string, launched proto.AssistantWriteBoundary) ([]string, error) {
	if !isMain {
		return nil, nil
	}
	snapshot := d.W122BoundarySnapshot(ctx)
	cfg, known := snapshot.Config(), snapshot.Known()
	fromLaunch := false
	if !known && launched.OSSandbox && !cfg.OSSandbox {
		cfg, fromLaunch = launched, true
	}
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if !fromLaunch && snapshot.Invalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.ValidateCodexBoundaryRoots(d.W122BoundaryHome(), cwd, d.W122BoundaryRoots(cfg, cwd), func(name string) error {
		return d.W122BoundaryRefusal("codex_writable_symlink", i18n.T(i18n.From(ctx), "rpc-errors.codex_writable_symlink", i18n.Args{"name": name}))
	})
}

// W122BoundaryResolveDeps supplies the session mode, logging and approval ask
// the boundary resolution uses.
type W122BoundaryResolveDeps interface {
	W122BoundaryLogf(format string, args ...any)
	W122BoundaryShortID(id string) string
	W122BoundaryModes(id string) (mode, effort string)
	W122BoundaryAsk(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error)
}

// W122BoundaryResolve turns a Confirm/Deny decision into an RPC resolution,
// asking for confirmation unless the mode or a continuation already forces
// the decision.
func W122BoundaryResolve(d W122BoundaryResolveDeps, ctx context.Context, ix proto.Interaction, decision writeboundary.Decision) (proto.Resolution, bool, error) {
	if decision.Action() != writeboundary.Confirm && decision.Action() != writeboundary.Deny {
		return proto.Resolution{}, false, nil
	}
	action := "deny"
	if decision.Action() == writeboundary.Confirm {
		action = "confirm"
	}
	d.W122BoundaryLogf("assistant_write_boundary action=%s kind=%q session=%s", action, decision.Kind(), d.W122BoundaryShortID(ix.SessionID))
	refused := proto.Resolution{Allow: proto.Bool(false), Reason: W122BoundaryReason, Message: decision.Reason()}
	if mode, _ := d.W122BoundaryModes(ix.SessionID); decision.Action() == writeboundary.Deny || ix.ContinueApprovalID != "" || mode == proto.ModePlan {
		return refused, true, nil
	}
	ix.Kind, ix.Summary = proto.IxPermission, i18n.T(i18n.From(ctx), "node-write-boundary.confirm")
	ix.AlwaysKeys, ix.AlwaysLabel, ix.EditableText, ix.WriteOperation = nil, "", "", true
	if resp, ok, err := d.W122BoundaryAsk(ctx, ix); err != nil || !ok || resp.Allow == nil || !*resp.Allow {
		return refused, true, err
	}
	return proto.Resolution{Allow: proto.Bool(true)}, true, nil
}
