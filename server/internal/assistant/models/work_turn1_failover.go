package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func familyExcluded(family string, excluded []string) bool {
	if family == "" || len(excluded) == 0 {
		return false
	}
	return slices.ContainsFunc(excluded, func(f string) bool {
		return strings.EqualFold(strings.TrimSpace(f), family)
	})
}

func (c *Component) sameFailoverCandidate(ctx context.Context, machine, candLauncher, candModel, failedLauncher, failedModel string) bool {
	candLauncher = strings.TrimSpace(candLauncher)
	failedLauncher = strings.TrimSpace(failedLauncher)
	if candLauncher == "" || failedLauncher == "" || candLauncher != failedLauncher {
		return false
	}
	candEff := cmp.Or(strings.TrimSpace(candModel), c.cachedLauncherDefaultModel(ctx, machine, candLauncher))
	failedEff := cmp.Or(strings.TrimSpace(failedModel), c.cachedLauncherDefaultModel(ctx, machine, failedLauncher))
	if failedEff == "" || candEff == "" {
		return true
	}
	return proto.SameLauncherModel(candEff, failedEff) ||
		matchesModelAliases(candEff, failedEff, c.capacityModelAliases(ctx, machine, failedLauncher, failedEff))
}

// ObserveWorkTurn1UpstreamFailure records a Turn-1 503 no_account / 529 overloaded work-agent
// failure into the per-(machine, launcher/scope, model) short capacity cooldown without mutating
// LauncherHealth (preserving healthy sibling models on multi-model gateways).
func (c *Component) ObserveWorkTurn1UpstreamFailure(
	ctx context.Context,
	machine string,
	sess proto.Session,
	fallbackLauncher, fallbackModel string,
	now time.Time,
) (failedLauncher, failedModel string) {
	if c == nil {
		return strings.TrimSpace(cmp.Or(sess.Launcher, fallbackLauncher)), strings.TrimSpace(cmp.Or(sessionObservedModel(&sess), fallbackModel))
	}
	if now.IsZero() {
		now = c.purposeHealth.clock()
	}
	failedLauncher = strings.TrimSpace(cmp.Or(sess.Launcher, fallbackLauncher))
	failedModel = strings.TrimSpace(cmp.Or(sessionObservedModel(&sess), fallbackModel, c.cachedLauncherDefaultModel(ctx, machine, failedLauncher)))
	if failedLauncher == "" || failedModel == "" {
		return failedLauncher, failedModel
	}
	errText, _ := LatestTurnError(sess)
	if kind, detail, ok := shortCooldownSessionFailure(sess, errText); ok {
		scope := cmp.Or(sess.QuotaScope(), c.LauncherQuotaScope(ctx, machine, failedLauncher))
		c.recordModelCapacityCooldownAtWithKind(ctx, machine, failedLauncher, scope, failedModel, sess.SessionID, kind, detail, sess.UpdatedAt, now)
	}
	return failedLauncher, failedModel
}

// HasWorkTurn1BackupConfig reports whether the given tier preset lists multiple candidates or
// the applicable purpose (PurposeReviewCode when readonly, plus agent.new) has configured
// launcher backups, without performing live node RPCs or probe mutations.
func (c *Component) HasWorkTurn1BackupConfig(ctx context.Context, preset string, readonly bool) bool {
	if c == nil {
		return false
	}
	preset = strings.TrimSpace(preset)
	if preset != "" {
		if p, _, err := c.executionTierCatalog(ctx); err == nil && p != nil {
			if name, ok := p.LookupTier(preset); ok {
				return len(p.Tiers[name].List()) > 1
			}
		}
		return false
	}
	if readonly {
		if rec, err := c.ModelRecord(ctx, PurposeReviewCode); err == nil && len(rec.FallbackList()) > 0 {
			return true
		}
	}
	if rec, err := c.ModelRecord(ctx, "agent.new"); err == nil && len(rec.FallbackList()) > 0 {
		return true
	}
	return false
}

// ResolveWorkTurn1Backup chooses a distinct healthy backup candidate on machine for a Turn-1
// zero-progress 503/529 work-agent failure. It supports both tiered candidates and purpose
// fallbacks while strictly preserving Readonly, ExcludeFamilies, and active cooldowns.
// When failedLauncher is empty (cross-machine detour), any healthy candidate on machine qualifies.
func (c *Component) ResolveWorkTurn1Backup(
	ctx context.Context,
	req LaunchResolveReq,
	machine, failedLauncher, failedModel string,
	readonly bool,
	excludeFamilies []string,
) (resolved assistantwire.ResolvedLaunchWire, pick *TierPick, toLauncher, toModel, toEffort string, ok bool) {
	if c == nil || strings.TrimSpace(machine) == "" {
		return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
	}
	machine = strings.TrimSpace(machine)
	req.Draft.Machine = machine
	req.Keep = nil
	req.TaskDispatch = true
	req.ExcludeFamilies = slices.Clone(excludeFamilies)
	req.ExcludeLauncher = strings.TrimSpace(failedLauncher)
	req.ExcludeModel = strings.TrimSpace(failedModel)
	if readonly {
		req.Draft.ReadonlyWork = true
		req.Draft.Capability = "readonly"
		req.Draft.LegacyPermissionMode = ""
		req.FailClosedReadonly = true
		req.Caller.Ceiling = "readonly"
	}
	preset := strings.TrimSpace(req.Draft.Preset)
	if preset != "" {
		req.Draft.Launcher = ""
		req.Draft.Model = ""
		req.Draft.Runtime = ""
		req.Draft.Channel = ""
		wire, tp, err := c.ResolveTaskPlacement(ctx, req)
		if err != nil || tp == nil || tp.QuotaBlocked || tp.GuardrailBlocked() {
			return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
		}
		if len(tp.Checks) > 0 && (tp.Candidate < 0 || tp.Candidate >= len(tp.Checks) || !tp.Checks[tp.Candidate].Available) {
			return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
		}
		toL := cmp.Or(wire.LegacyLauncher, wire.Runtime)
		toM := wire.EffectiveModel()
		if toL == "" || c.sameFailoverCandidate(ctx, machine, toL, toM, failedLauncher, failedModel) {
			return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
		}
		avail := c.dispatchAvailability(ctx, machine, true)
		avail.now = c.purposeHealth.clock()
		if st := avail.CheckQuota(ctx, toL, toM); !st.Available {
			return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
		}
		effM := cmp.Or(toM, c.cachedLauncherDefaultModel(ctx, machine, toL))
		if familyExcluded(CandidateFamily(cmp.Or(wire.Agent, wire.Runtime), effM), excludeFamilies) {
			return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
		}
		return wire, tp, toL, toM, wire.Effort, true
	}

	_ = c.ZshrcLaunchers(ctx, false)
	purposes := []string{"agent.new"}
	if readonly {
		purposes = []string{PurposeReviewCode, "agent.new"}
	}
	var cands []assistantwire.ModelBinding
	for _, purpose := range purposes {
		list, err := c.LauncherCandidates(WithPoolMachine(ctx, machine), purpose)
		if err == nil && len(list) > 1 {
			cands = list
			break
		}
		if err == nil && len(list) == 1 && failedLauncher == "" {
			cands = list
			break
		}
	}
	if len(cands) == 0 {
		return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
	}
	avail := c.dispatchAvailability(ctx, machine, true)
	avail.now = c.purposeHealth.clock()
	for _, cand := range cands {
		candLauncher, isL := strings.CutPrefix(strings.TrimSpace(cand.Provider), "launcher.")
		if !isL || candLauncher == "" || proto.IsExternalLauncher(candLauncher) {
			continue
		}
		candModel := strings.TrimSpace(cand.Model)
		if c.sameFailoverCandidate(ctx, machine, candLauncher, candModel, failedLauncher, failedModel) {
			continue
		}
		status := avail.CheckQuota(ctx, candLauncher, candModel)
		if !status.Available {
			continue
		}
		candEffModel := cmp.Or(candModel, c.cachedLauncherDefaultModel(ctx, machine, candLauncher), strings.TrimSpace(status.target.Model))
		candAgent := cmp.Or(status.agent, c.LauncherAgent(ctx, machine, candLauncher))
		if familyExcluded(CandidateFamily(candAgent, candEffModel), excludeFamilies) {
			continue
		}
		if readonly && !ReplacementReadonlyCompatible(candLauncher, candAgent, status.target.Source) {
			continue
		}
		if c.TaskGuardrailBlock(ctx, machine, candLauncher, candEffModel) != nil {
			continue
		}
		candReq := req
		candReq.Draft.Preset = ""
		candReq.Draft.Launcher = candLauncher
		candReq.Draft.Model = candModel
		candReq.Draft.Effort = strings.TrimSpace(cand.Effort)
		candReq.Draft.Runtime = ""
		candReq.Draft.Channel = ""
		candReq.SkipModelDefaults = candModel == ""
		candReq.KeepLegacyDefaults = true
		wire, tp, rerr := c.ResolveTaskPlacement(ctx, candReq)
		if rerr != nil || (tp != nil && (tp.QuotaBlocked || tp.GuardrailBlocked())) {
			continue
		}
		toL := cmp.Or(wire.LegacyLauncher, wire.Runtime)
		toM := wire.EffectiveModel()
		if toL == "" || c.sameFailoverCandidate(ctx, machine, toL, toM, failedLauncher, failedModel) {
			continue
		}
		if familyExcluded(CandidateFamily(cmp.Or(wire.Agent, wire.Runtime, candAgent), cmp.Or(toM, candEffModel)), excludeFamilies) {
			continue
		}
		return wire, tp, toL, toM, wire.Effort, true
	}
	return assistantwire.ResolvedLaunchWire{}, nil, "", "", "", false
}
