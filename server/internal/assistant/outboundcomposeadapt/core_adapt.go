package outboundcomposeadapt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type aiClientCompleter struct {
	client *ai.Client
}

func (a aiClientCompleter) Complete(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
	temp := req.Temperature()
	reply, err := a.client.Chat(ctx, ai.Request{
		System:          req.SystemPrompt(),
		Messages:        []ai.Message{{Role: ai.RoleUser, Content: req.UserPrompt()}},
		MaxTokens:       req.MaxTokens(),
		BoundOutput:     true,
		DisableThinking: true,
		Temperature:     &temp,
	})
	if err != nil {
		return outboundcompose.CompletionResponse{}, err
	}
	return outboundcompose.NewCompletionResponse(
		reply.Text,
		reply.Truncated,
		reply.Model,
		reply.Usage.InputTokens,
		reply.Usage.OutputTokens,
	), nil
}

// OwnerStyleSamplesFunc fetches recent pure hand-typed owner messages for an IM target,
// strictly excluding agent/model-authored sends and respecting privacy/visibility boundaries.
// When allowBackfill is false, only target-chat samples may be returned.
type OwnerStyleSamplesFunc func(ctx context.Context, channel, target, account string, isGroup, allowBackfill bool, maxSamples int) ([]string, bool)

const voiceCalibrationSampleLimit = 20

// WithOwnerStyleSamples registers a read-only pure hand-typed owner sample provider for IM
// VoiceCalibration without expanding outboundcomposeadapt.Host.
func WithOwnerStyleSamples(fn OwnerStyleSamplesFunc) ComponentOption {
	return func(c *Component) {
		if c != nil {
			c.ownerStyleSamples = fn
		}
	}
}

// WithCompleter overrides the single-clock tool-less Completer used by the Core communication primitive.
func WithCompleter(completer outboundcompose.Completer) ComponentOption {
	return func(c *Component) {
		if c != nil {
			c.completer = completer
		}
	}
}

// WithActionLedger overrides the bounded ActionReceipt ring ledger and circuit breaker.
func WithActionLedger(ledger *outboundreceipt.ActionLedger) ComponentOption {
	return func(c *Component) {
		if c != nil && ledger != nil {
			c.actionLedger = ledger
		}
	}
}

// WithLegacyHookFallbackForTest enables the legacy hook enforce fallback when no direct
// Completer/ComposeModel is wired. Production components leave this false so a missing direct
// model fails open with skipped_no_model instead of invoking the legacy 4s IPC hook.
func WithLegacyHookFallbackForTest() ComponentOption {
	return func(c *Component) {
		if c != nil {
			c.legacyHookFallback = true
		}
	}
}

// ActionLedger returns the component's bounded end-to-end ActionReceipt ledger.
func (c *Component) ActionLedger() *outboundreceipt.ActionLedger {
	if c == nil {
		return nil
	}
	return c.actionLedger
}

// IntentPrivacyText joins every textual field of intent so privacy scanners screen structured
// disclosable_facts, requested_action, decision_evidence, and refs alongside editable draft text.
func IntentPrivacyText(intent outboundcompose.OutboundIntent) string {
	if !intent.HasContent() {
		return ""
	}
	var parts []string
	for _, s := range []string{intent.Topic(), intent.WhyNow(), intent.RequestedAction(), intent.DecisionEvidence()} {
		if t := strings.TrimSpace(s); t != "" {
			parts = append(parts, t)
		}
	}
	for _, f := range intent.DisclosableFacts() {
		if t := strings.TrimSpace(f.Text()); t != "" {
			parts = append(parts, t)
		}
	}
	for _, r := range intent.Refs() {
		for _, s := range []string{r.ID(), r.Title(), r.URL(), r.MissingURLReason()} {
			if t := strings.TrimSpace(s); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// JoinPrivacyText appends IntentPrivacyText(intent) to base when intent carries structured text.
func JoinPrivacyText(base string, intent outboundcompose.OutboundIntent) string {
	extra := IntentPrivacyText(intent)
	if extra == "" {
		return base
	}
	if strings.TrimSpace(base) == "" {
		return extra
	}
	return base + "\n" + extra
}

// BeginMessageSendIngress allocates a pre-skip action_id BEFORE any validation, skip, or fast-path
// decision so the universal denominator includes every send attempt.
func (c *Component) BeginMessageSendIngress() string {
	id := outboundreceipt.NewActionID()
	if id == "" {
		id = outboundvoice.NewOutboundEventID()
	}
	if c != nil && c.actionLedger != nil {
		c.actionLedger.BeginAction(id, "", "", outboundreceipt.AudienceUnknown, false, outboundreceipt.EligibilitySkippedOther)
	}
	return id
}

// RecordRenderedCard stamps the actual announced card body hash onto ActionReceipt strictly from
// the card/suggestion publish side (never self-reported by the generator).
func (c *Component) RecordRenderedCard(actionID, renderedText string) {
	if c == nil || c.actionLedger == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	c.actionLedger.RecordRenderedCard(actionID, outboundreceipt.HashPayload(renderedText))
}

// RecordRenderAborted settles a paid model call whose card was cancelled/aborted before rendering.
func (c *Component) RecordRenderAborted(actionID string) {
	if c == nil || c.actionLedger == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	c.actionLedger.RecordRenderAborted(actionID)
}

// RecordFrozenRendered stamps rendered card/suggestion text for res when it carries an action token.
func (c *Component) RecordFrozenRendered(res *FrozenPublishResult, renderedText string) {
	if res != nil && res.actionToken != "" {
		c.RecordRenderedCard(res.actionToken, renderedText)
	}
}

// RecordFrozenRenderAborted settles res as aborted if it was not already rendered.
func (c *Component) RecordFrozenRenderAborted(res *FrozenPublishResult) {
	if res != nil && res.actionToken != "" {
		c.RecordRenderAborted(res.actionToken)
	}
}

// RecordCardWithdrawnBeforeRender records owner withdrawal of an in-flight composing card and
// releases any bound half-open probe WITHOUT penalizing user withdrawal as a system failure.
func (c *Component) RecordCardWithdrawnBeforeRender(actionID string) {
	if c == nil || c.actionLedger == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	c.actionLedger.RecordUserResolution(actionID, outboundreceipt.ResolutionWithdrawn, "")
	c.actionLedger.ReleaseProbe(actionID, false)
}

// RecordCardDiscarded records owner decline, withdrawal, or expiry on ActionReceipt using a
// strict discard-status whitelist so normal FinishPrepared("resolved"|"failed") notifications
// never overwrite an approved card's UserResolution.
func (c *Component) RecordCardDiscarded(actionID, status string) {
	if c == nil || c.actionLedger == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	var res outboundreceipt.UserResolution
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "denied":
		res = outboundreceipt.ResolutionDeclined
	case "expired":
		res = outboundreceipt.ResolutionExpired
	case "cancelled", "withdrawn", "dismissed", "stale":
		res = outboundreceipt.ResolutionWithdrawn
	default:
		return
	}
	c.actionLedger.RecordUserResolution(actionID, res, "")
}

// RecordActionSettlement records user resolution (for card sends) and platform delivery outcome
// with approved and sent payload hashes onto ActionReceipt.
func (c *Component) RecordActionSettlement(
	actionID, channel, origin, kind string,
	edited, identitySwitched bool,
	approvedHash, sentHash string,
	already bool,
	sendErr, errRefused, errUnavailable error,
) {
	if c == nil || c.actionLedger == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	if fastPathSkipReason(kind) != "" {
		c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilitySkippedOther)
		outcome := outboundreceipt.PlatformUncoveredBypass
		if sendErr != nil {
			outcome = mapPlatformOutcome(already, sendErr, errRefused, errUnavailable)
		}
		c.actionLedger.RecordPlatformOutcome(actionID, outcome, approvedHash, sentHash)
		return
	}
	if kind == "card" || kind == "autonomous" {
		res := outboundreceipt.ResolutionAllowedUnedited
		if edited {
			res = outboundreceipt.ResolutionAllowedEdited
		} else if identitySwitched {
			res = outboundreceipt.ResolutionAllowedIdentitySwitched
		}
		c.actionLedger.RecordUserResolution(actionID, res, approvedHash)
	}
	outcome := mapPlatformOutcome(already, sendErr, errRefused, errUnavailable)
	c.actionLedger.RecordPlatformOutcome(actionID, outcome, approvedHash, sentHash)
}

func mapPlatformOutcome(already bool, sendErr, errRefused, errUnavailable error) outboundreceipt.PlatformOutcome {
	if sendErr == nil {
		if already {
			return outboundreceipt.PlatformAlreadyDelivered
		}
		return outboundreceipt.PlatformSent
	}
	if errRefused != nil && errors.Is(sendErr, errRefused) {
		return outboundreceipt.PlatformRefused
	}
	if errUnavailable != nil && errors.Is(sendErr, errUnavailable) {
		return outboundreceipt.PlatformUnavailable
	}
	return outboundreceipt.PlatformUnknown
}

// BuildMessageSendIntent constructs a first-class OutboundIntent from validated message_send
// intent fields for the Core communication primitive.
func BuildMessageSendIntent(
	purpose visiblewrite.IntentPurpose,
	requestedAction string,
	facts []string,
	refs []outboundcompose.IntentRef,
	decisionEvidence, audienceHint string,
	isGroup bool,
	register visiblewrite.AudienceRegister,
	privacy visiblewrite.PrivacyScope,
) outboundcompose.OutboundIntent {
	audience := outboundcompose.AudienceIMDM
	if isGroup {
		audience = outboundcompose.AudienceIMGroup
	}
	rec := outboundcompose.NewRecipientProfile(audience, true, 0, register, privacy, audienceHint)
	disclosable := make([]outboundcompose.DisclosableFact, 0, len(facts))
	for _, f := range facts {
		if df := outboundcompose.NewDisclosableFact(f, visiblewrite.EpistemicObserved, "caller_intent"); df.Valid() {
			disclosable = append(disclosable, df)
		}
	}
	var opts []outboundcompose.OutboundIntentOption
	if requestedAction != "" {
		opts = append(opts, outboundcompose.WithRequestedAction(requestedAction))
	}
	if len(disclosable) > 0 {
		opts = append(opts, outboundcompose.WithDisclosableFacts(disclosable))
	}
	if len(refs) > 0 {
		opts = append(opts, outboundcompose.WithIntentRefs(refs))
	}
	if decisionEvidence != "" {
		opts = append(opts, outboundcompose.WithDecisionEvidence(decisionEvidence))
	}
	return outboundcompose.NewOutboundIntent(rec, purpose, opts...)
}

func (c *Component) resolveCoreCompleter(ctx context.Context) outboundcompose.Completer {
	if c == nil {
		return nil
	}
	if c.completer != nil {
		return c.completer
	}
	if c.host != nil {
		if client := c.host.ComposeModel(ctx); client != nil {
			return aiClientCompleter{client: client}
		}
	}
	return nil
}

func (c *Component) dispatchEnforce(
	runCtx context.Context,
	pendingID string,
	env visiblewrite.Envelope,
	pack outboundcompose.ContextPack,
	req AsyncPublishRequest,
) FrozenPublishResult {
	actionID := cmp.Or(req.eventID, pendingID)
	if completer := c.resolveCoreCompleter(runCtx); completer != nil {
		return c.composeEnforceCore(runCtx, pendingID, env, pack, req, completer)
	}
	hasExplicitIntent := reqHasExplicitIntent(req)
	if hasExplicitIntent {
		if c.actionLedger != nil && actionID != "" {
			c.actionLedger.UpdateEligibility(actionID, env.Channel().String(), env.Origin().String(), outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedNoModel)
		}
		c.RecordComposeSkipped(req, FunnelReasonNoProvider)
		intent := buildEffectiveCoreIntent(req, env, pack)
		degraded := outboundcompose.CoreCompose(runCtx, nil, intent, env, pack, req.deadline, c.now)
		return freezeCoreResult(pendingID, actionID, env, intent, degraded, true)
	}
	if c.legacyHookFallback && c.hook != nil {
		if c.hook.ProviderCount() == 0 && c.actionLedger != nil && req.eventID != "" {
			c.actionLedger.UpdateEligibility(req.eventID, env.Channel().String(), env.Origin().String(), outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedNoModel)
		}
		res := c.composeEnforceViaHook(runCtx, pendingID, env, pack, req)
		res.actionToken = actionID
		res.deterministicWarnings = enforceBaselineDeterministicWarnings(env, req, res.baselineText)
		return res
	}
	if c.actionLedger != nil && actionID != "" {
		c.actionLedger.UpdateEligibility(actionID, env.Channel().String(), env.Origin().String(), outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedNoModel)
	}
	c.RecordComposeSkipped(req, FunnelReasonNoProvider)
	res := freezeDirectBaseline(pendingID, env)
	res.actionToken = actionID
	res.deterministicWarnings = enforceBaselineDeterministicWarnings(env, req, res.baselineText)
	return res
}

func (c *Component) composeEnforceCore(
	runCtx context.Context,
	pendingID string,
	env visiblewrite.Envelope,
	pack outboundcompose.ContextPack,
	req AsyncPublishRequest,
	completer outboundcompose.Completer,
) FrozenPublishResult {
	channel := env.Channel().String()
	origin := env.Origin().String()
	actionID := cmp.Or(req.eventID, pendingID)
	emit := func(stage string, extra ...FunnelOption) {
		opts := []FunnelOption{
			WithFunnelEventID(req.eventID),
			WithFunnelChannel(channel),
			WithFunnelOrigin(origin),
			WithFunnelIdentity(req.identity),
			WithFunnelMode(FunnelModeEnforce),
		}
		c.RecordFunnelEvent(NewFunnelEvent(FunnelCheckerCompose, stage, append(opts, extra...)...))
	}

	hasExplicitIntent := reqHasExplicitIntent(req)
	if req.Verbatim() || req.UserEdited() {
		elig := outboundreceipt.EligibilitySkippedOther
		skipReason := FunnelReasonOwnerAuthored
		if req.Verbatim() {
			elig = outboundreceipt.EligibilitySkippedVerbatim
			skipReason = FunnelReasonUnknown
		}
		if c.actionLedger != nil && actionID != "" {
			c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, elig)
		}
		c.RecordComposeSkipped(req, skipReason)
		res := freezeHookBaseline(pendingID, env, newComposeOutcome(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone, nil, 0), nil, nil)
		res.actionToken = actionID
		return res
	}
	if !hasExplicitIntent {
		if eligible, reason := outboundcompose.CheckEligibility(env, req.Verbatim(), req.UserEdited()); !eligible {
			if c.actionLedger != nil && actionID != "" {
				c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilitySkippedOther)
			}
			c.RecordComposeSkipped(req, mapEligibilitySkipReason(reason))
			res := freezeHookBaseline(pendingID, env, newComposeOutcome(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone, nil, 0), nil, nil)
			res.actionToken = actionID
			return res
		}
	}

	// Paid-gen-zero-render auto circuit breaker: skip paid LLM call when OPEN or probe slot busy.
	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if c.actionLedger != nil && !c.actionLedger.AllowPaidGeneration(actionID, nowFn()) {
		c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedBreakerOpen)
		emit(FunnelStageSkipped, WithFunnelReason(FunnelReasonUnavailable))
		intent := buildEffectiveCoreIntent(req, env, pack)
		degraded := outboundcompose.CoreCompose(runCtx, nil, intent, env, pack, req.deadline, nowFn)
		return freezeCoreResult(pendingID, actionID, env, intent, degraded, hasExplicitIntent)
	}

	// Ensure a panic or non-model early return inside CoreCompose always releases any bound half-open probe.
	probeSettled := false
	panicked := true
	defer func() {
		if !probeSettled && c.actionLedger != nil && actionID != "" {
			c.actionLedger.ReleaseProbe(actionID, panicked)
		}
	}()

	intent := c.buildEffectiveCoreIntentWithVoice(runCtx, req, env, pack)
	if c.actionLedger != nil && actionID != "" {
		c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	}
	res := outboundcompose.CoreCompose(
		runCtx, completer, intent, env, pack, req.deadline, nowFn,
		outboundcompose.WithSurfacePrompts(prompts.RenderCoreComposeIM(), prompts.RenderCoreComposeDoc()),
	)
	panicked = false

	if c.actionLedger != nil && actionID != "" {
		var warnings []string
		if res.Adopted() {
			warnings = res.PreSendWarnings()
		}
		callRec := outboundreceipt.NewModelCallRecord(
			res.ModelCalled(),
			res.ModelName(),
			res.InputTokens(),
			res.OutputTokens(),
			res.LatencyMS(),
			mapCoreCallOutcome(res),
			outboundreceipt.HashPayload(res.CandidateText()),
			mapCoreAirlockOutcome(res),
			warnings...,
		)
		c.actionLedger.RecordModelCall(actionID, callRec)
		if res.ModelCalled() {
			probeSettled = true
		}
	}

	if res.ModelCalled() {
		emit(FunnelStageInvoked, WithFunnelLatencyMS(res.LatencyMS()))
	}
	if res.Adopted() {
		emit(FunnelStageApplied, WithFunnelLatencyMS(res.LatencyMS()))
		return freezeCoreResult(pendingID, actionID, env, intent, res, hasExplicitIntent)
	}
	failReason := FunnelReasonProviderError
	switch res.Fallback() {
	case outboundcompose.FallbackTimeout:
		failReason = FunnelReasonTimeout
	case outboundcompose.FallbackGuard, outboundcompose.FallbackLengthBudget:
		failReason = FunnelReasonAirlockRejected
	case outboundcompose.FallbackEmptyOutput:
		failReason = FunnelReasonEmptyCandidate
	}
	emit(FunnelStageFailed, WithFunnelReason(failReason), WithFunnelFindings(len(res.GuardCodes()), sanitizeFunnelCodes(res.GuardCodes())), WithFunnelLatencyMS(res.LatencyMS()))
	return freezeCoreResult(pendingID, actionID, env, intent, res, hasExplicitIntent)
}

func (c *Component) allowLegacyShadowHook() bool {
	return c != nil && c.hook != nil && (c.legacyHookFallback || c.host == nil)
}

func (c *Component) checkShadowEligibility(
	pendingID, actionID string,
	env visiblewrite.Envelope,
	req AsyncPublishRequest,
) (FrozenPublishResult, bool) {
	channel := env.Channel().String()
	origin := env.Origin().String()
	hasExplicitIntent := reqHasExplicitIntent(req)
	if req.Verbatim() || req.UserEdited() {
		elig := outboundreceipt.EligibilitySkippedOther
		skipReason := FunnelReasonOwnerAuthored
		if req.Verbatim() {
			elig = outboundreceipt.EligibilitySkippedVerbatim
			skipReason = FunnelReasonUnknown
		}
		if c.actionLedger != nil && actionID != "" {
			c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, elig)
		}
		c.RecordComposeSkipped(req, skipReason)
		res := freezeHookBaseline(pendingID, env, newComposeOutcome(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone, nil, 0), nil, nil)
		res.actionToken = actionID
		return res, false
	}
	if !hasExplicitIntent {
		if eligible, reason := outboundcompose.CheckEligibility(env, req.Verbatim(), req.UserEdited()); !eligible {
			if c.actionLedger != nil && actionID != "" {
				c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilitySkippedOther)
			}
			c.RecordComposeSkipped(req, mapEligibilitySkipReason(reason))
			res := freezeHookBaseline(pendingID, env, newComposeOutcome(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone, nil, 0), nil, nil)
			res.actionToken = actionID
			return res, false
		}
	}
	return FrozenPublishResult{}, true
}

func (c *Component) dispatchShadow(
	runCtx context.Context,
	pendingID string,
	env visiblewrite.Envelope,
	pack outboundcompose.ContextPack,
	req AsyncPublishRequest,
) FrozenPublishResult {
	actionID := cmp.Or(req.eventID, pendingID)
	// Evaluate verbatim / user-edited / trivial-draft eligibility BEFORE model lookup so
	// ineligible shadow drafts never misreport skipped_no_model or invoke fallback hooks.
	if ineligibleRes, ok := c.checkShadowEligibility(pendingID, actionID, env, req); !ok {
		return ineligibleRes
	}
	if completer := c.resolveCoreCompleter(runCtx); completer != nil {
		return c.composeShadowCore(runCtx, pendingID, env, pack, req, completer)
	}
	if c.allowLegacyShadowHook() {
		c.runModeBridge(runCtx)
		prep := visiblewrite.PrepareEnvelope(env)
		wireReq := buildMessageEnforceRequest(env, prep, pack)
		ran, skipReason, count, providers, latency, timedOut := c.hook.prepareMessageShadow(runCtx, wireReq)
		c.recordHookPrepareShadowFunnel(env.Channel().String(), env.Origin().String(), req.identity, req.eventID, ran, skipReason, count, providers, latency, timedOut)
		res := freezeDirectBaseline(pendingID, env)
		res.actionToken = actionID
		return res
	}
	if c.actionLedger != nil && actionID != "" {
		c.actionLedger.UpdateEligibility(actionID, env.Channel().String(), env.Origin().String(), outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilitySkippedNoModel)
	}
	c.RecordComposeSkipped(req, FunnelReasonNoProvider)
	res := freezeDirectBaseline(pendingID, env)
	res.actionToken = actionID
	return res
}

func (c *Component) composeShadowCore(
	runCtx context.Context,
	pendingID string,
	env visiblewrite.Envelope,
	pack outboundcompose.ContextPack,
	req AsyncPublishRequest,
	completer outboundcompose.Completer,
) FrozenPublishResult {
	channel := env.Channel().String()
	origin := env.Origin().String()
	actionID := cmp.Or(req.eventID, pendingID)
	emit := func(stage string, extra ...FunnelOption) {
		opts := []FunnelOption{
			WithFunnelEventID(req.eventID),
			WithFunnelChannel(channel),
			WithFunnelOrigin(origin),
			WithFunnelIdentity(req.identity),
			WithFunnelMode(FunnelModeShadow),
		}
		c.RecordFunnelEvent(NewFunnelEvent(FunnelCheckerCompose, stage, append(opts, extra...)...))
	}
	freezeShadowBaseline := func(oc composeOutcome) FrozenPublishResult {
		res := freezeHookBaseline(pendingID, env, oc, nil, nil)
		res.actionToken = actionID
		return res
	}

	// Breaker isolation (aligned with doc shadow): NEVER call AllowPaidGeneration or ReleaseProbe
	// in ModeShadow so shadow never steals or wedges a ModeEnforce HalfOpen probe slot.
	if c.actionLedger != nil && c.actionLedger.BreakerState() != outboundreceipt.BreakerClosed {
		if actionID != "" {
			c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilitySkippedBreakerOpen)
		}
		emit(FunnelStageSkipped, WithFunnelReason(FunnelReasonUnavailable))
		return freezeShadowBaseline(newComposeOutcome(outboundcompose.OutcomeFallbackCircuitOpen, outboundcompose.FallbackCircuitOpen, nil, 0))
	}

	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	intent := c.buildEffectiveCoreIntentWithVoice(runCtx, req, env, pack)

	if c.actionLedger != nil && actionID != "" {
		c.actionLedger.UpdateEligibility(actionID, channel, origin, outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilityEligible)
	}
	res := outboundcompose.CoreCompose(
		runCtx, completer, intent, env, pack, req.deadline, nowFn,
		outboundcompose.WithSurfacePrompts(prompts.RenderCoreComposeIM(), prompts.RenderCoreComposeDoc()),
	)

	if c.actionLedger != nil && actionID != "" {
		var warnings []string
		if res.Adopted() {
			warnings = res.PreSendWarnings()
		}
		callRec := outboundreceipt.NewModelCallRecord(
			res.ModelCalled(),
			res.ModelName(),
			res.InputTokens(),
			res.OutputTokens(),
			res.LatencyMS(),
			mapCoreCallOutcome(res),
			outboundreceipt.HashPayload(res.CandidateText()),
			mapCoreAirlockOutcome(res),
			warnings...,
		)
		c.actionLedger.RecordShadowModelCall(actionID, callRec)
	}

	if res.ModelCalled() {
		emit(FunnelStageInvoked, WithFunnelLatencyMS(res.LatencyMS()))
	}
	if res.Adopted() {
		emit(FunnelStageApplied, WithFunnelLatencyMS(res.LatencyMS()))
	} else {
		failReason := FunnelReasonProviderError
		switch res.Fallback() {
		case outboundcompose.FallbackTimeout:
			failReason = FunnelReasonTimeout
		case outboundcompose.FallbackGuard, outboundcompose.FallbackLengthBudget:
			failReason = FunnelReasonAirlockRejected
		case outboundcompose.FallbackEmptyOutput:
			failReason = FunnelReasonEmptyCandidate
		}
		emit(FunnelStageFailed, WithFunnelReason(failReason), WithFunnelFindings(len(res.GuardCodes()), sanitizeFunnelCodes(res.GuardCodes())), WithFunnelLatencyMS(res.LatencyMS()))
	}
	return freezeShadowBaseline(newComposeOutcome(res.Outcome(), res.Fallback(), res.GuardCodes(), res.LatencyMS()))
}

func (c *Component) buildEffectiveCoreIntentWithVoice(ctx context.Context, req AsyncPublishRequest, env visiblewrite.Envelope, pack outboundcompose.ContextPack) outboundcompose.OutboundIntent {
	intent := buildEffectiveCoreIntent(req, env, pack)
	rec := intent.Recipient()
	if !env.Scope().Valid() ||
		!req.contextReq.TargetScope().Valid() ||
		!rec.Privacy().Valid() ||
		env.Scope() == visiblewrite.PrivacyOwnerPrivate ||
		req.contextReq.TargetScope() == visiblewrite.PrivacyOwnerPrivate ||
		rec.Privacy() == visiblewrite.PrivacyOwnerPrivate {
		return intent.WithVoiceCalibration(outboundcompose.VoiceCalibration{})
	}
	if c == nil || c.ownerStyleSamples == nil {
		return intent
	}
	if rec.VoiceCalibration().Valid() {
		return intent
	}
	aud := rec.Audience()
	if (aud != outboundcompose.AudienceIMDM && aud != outboundcompose.AudienceIMGroup) || env.Channel() != visiblewrite.ChannelIM {
		return intent
	}
	channel := strings.TrimSpace(req.contextReq.Channel())
	target := strings.TrimSpace(req.contextReq.Target())
	if channel == "" || target == "" {
		return intent
	}
	bucket := outboundcompose.ResolveVoiceBucket(aud, rec.Register())
	if !bucket.Valid() {
		return intent
	}
	allowBackfill := (bucket == outboundcompose.VoiceBucketPeerDM || bucket == outboundcompose.VoiceBucketTeamGroup) &&
		env.Scope() != visiblewrite.PrivacyPublic &&
		req.contextReq.TargetScope() != visiblewrite.PrivacyPublic &&
		rec.Privacy() != visiblewrite.PrivacyPublic
	samples, ok := c.ownerStyleSamples(ctx, channel, target, req.contextReq.AccountScope(), aud == outboundcompose.AudienceIMGroup, allowBackfill, voiceCalibrationSampleLimit)
	if !ok || len(samples) == 0 {
		return intent
	}
	cal := outboundcompose.BuildVoiceCalibration(bucket, samples)
	if !cal.Valid() {
		return intent
	}
	return intent.WithVoiceCalibration(cal)
}

func buildEffectiveCoreIntent(req AsyncPublishRequest, env visiblewrite.Envelope, pack outboundcompose.ContextPack) outboundcompose.OutboundIntent {
	if req.intent != nil && req.intent.HasContent() {
		in := *req.intent
		rec := in.Recipient()
		aud := rec.Audience()
		if pack.IsGroup() && aud == outboundcompose.AudienceIMDM {
			aud = outboundcompose.AudienceIMGroup
		}
		if env.Channel() == visiblewrite.ChannelDoc {
			aud = outboundcompose.AudienceDoc
		}
		var reg visiblewrite.AudienceRegister
		if rec.RegisterExplicit() {
			reg = outboundcompose.MergeAudienceRegister(rec.Register(), env.AudienceRegister(), pack.AudienceRegister())
		} else {
			reg = outboundcompose.MergeAudienceRegister(env.AudienceRegister(), pack.AudienceRegister())
		}
		count := rec.RecipientCount()
		if count == 0 && pack.RecipientCount() > 0 {
			count = pack.RecipientCount()
		}
		enriched := outboundcompose.NewRecipientProfile(aud, rec.ExternalHuman(), count, reg, env.Scope(), rec.Cue())
		if cal := rec.VoiceCalibration(); cal.Valid() {
			enriched = enriched.WithVoiceCalibration(cal)
		}
		opts := []outboundcompose.OutboundIntentOption{
			outboundcompose.WithIntentContext(in.Topic(), in.WhyNow()),
			outboundcompose.WithRequestedAction(cmp.Or(in.RequestedAction(), env.Ask())),
			outboundcompose.WithDecisionEvidence(in.DecisionEvidence()),
			outboundcompose.WithIntentRefs(in.Refs()),
		}
		if in.HasExplicitFacts() {
			opts = append(opts, outboundcompose.WithDisclosableFacts(in.DisclosableFacts()))
		} else if !in.UsesExplicitIntent() || in.RequestedAction() == "" {
			prep := visiblewrite.PrepareEnvelope(env)
			opts = append(opts, outboundcompose.WithSynthesizedFact(prep.NormalizedDraft()))
		}
		return outboundcompose.NewOutboundIntent(enriched, in.Purpose(), opts...)
	}

	prep := visiblewrite.PrepareEnvelope(env)
	aud := outboundcompose.AudienceIMDM
	if env.Channel() == visiblewrite.ChannelDoc {
		aud = outboundcompose.AudienceDoc
	} else if pack.IsGroup() {
		aud = outboundcompose.AudienceIMGroup
	}
	reg := outboundcompose.MergeAudienceRegister(env.AudienceRegister(), pack.AudienceRegister())
	rec := outboundcompose.NewRecipientProfile(aud, true, pack.RecipientCount(), reg, env.Scope(), "")
	purpose := outboundcompose.ResolveEffectivePurpose(env)
	var refs []outboundcompose.IntentRef
	for _, u := range env.Links() {
		if strings.TrimSpace(u) != "" {
			refs = append(refs, outboundcompose.NewIntentRef("", "", u, ""))
		}
	}
	return outboundcompose.NewOutboundIntent(
		rec, purpose,
		outboundcompose.WithRequestedAction(env.Ask()),
		outboundcompose.WithSynthesizedFact(prep.NormalizedDraft()),
		outboundcompose.WithIntentRefs(refs),
	)
}

func reqHasExplicitIntent(req AsyncPublishRequest) bool {
	return req.intent != nil && req.intent.UsesExplicitIntent() && (req.intent.HasExplicitFacts() || req.intent.RequestedAction() != "")
}

func mapCoreCallOutcome(res outboundcompose.CoreComposeResult) outboundreceipt.CallOutcome {
	if !res.ModelCalled() {
		return outboundreceipt.CallNone
	}
	if res.Fallback() == outboundcompose.FallbackTimeout {
		return outboundreceipt.CallTimeout
	}
	if res.Truncated() && !res.Adopted() {
		return outboundreceipt.CallTruncated
	}
	switch res.Fallback() {
	case outboundcompose.FallbackProviderError, outboundcompose.FallbackEmptyOutput:
		return outboundreceipt.CallError
	}
	return outboundreceipt.CallOK
}

func mapCoreAirlockOutcome(res outboundcompose.CoreComposeResult) outboundreceipt.AirlockOutcome {
	if !res.ModelCalled() {
		return outboundreceipt.AirlockNone
	}
	if res.Adopted() {
		return outboundreceipt.AirlockPassed
	}
	if res.RejectCode() == "fabricated_url" || slices.Contains(res.GuardCodes(), visiblewrite.DiagUnauthorizedFreeTextURL.String()) {
		return outboundreceipt.AirlockRejectedFabricatedURL
	}
	for _, code := range res.GuardCodes() {
		switch code {
		case visiblewrite.DiagUnauthorizedSlot.String(),
			visiblewrite.DiagUnresolvedReference.String(),
			visiblewrite.DiagUnauthorizedFreeTextMention.String(),
			visiblewrite.DiagRawNativeTag.String():
			return outboundreceipt.AirlockRejectedMentionOrSlot
		case visiblewrite.DiagInvisibleControlChars.String():
			return outboundreceipt.AirlockRejectedBudgetOrControl
		}
	}
	if res.RejectCode() == "length_budget_exceeded" || res.RejectCode() == "invisible_control_chars" {
		return outboundreceipt.AirlockRejectedBudgetOrControl
	}
	return outboundreceipt.AirlockDegradedPlain
}

func freezeCoreResult(pendingID, eventID string, env visiblewrite.Envelope, intent outboundcompose.OutboundIntent, res outboundcompose.CoreComposeResult, hasExplicitIntent bool) FrozenPublishResult {
	prep := visiblewrite.PrepareEnvelope(env)
	baseline := prep.BaselineBody()
	finalText := res.Text()
	if strings.TrimSpace(finalText) == "" {
		finalText = baseline
	}
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	frozenEnv := cloneEnvelope(env, pendingID, finalText)
	oc := newComposeOutcome(res.Outcome(), res.Fallback(), res.GuardCodes(), res.LatencyMS())
	isIM := env.Channel() == visiblewrite.ChannelIM && !outboundcompose.IsDocSurface(intent, env)
	var warnings, detWarnings []string
	if res.Adopted() {
		warnings = res.PreSendWarnings()
		if isIM && strings.TrimSpace(baseline) != "" {
			detWarnings = outboundcompose.MissingRequiredRefWarnings(baseline, intent)
		}
	} else if res.Degraded() {
		detWarnings = res.FallbackWarnings()
		if len(detWarnings) == 0 && isIM && strings.TrimSpace(baseline) != "" {
			detWarnings = outboundcompose.MissingRequiredRefWarnings(baseline, intent)
		}
	}
	return FrozenPublishResult{
		pendingActionID:        pendingID,
		actionToken:            eventID,
		finalText:              finalText,
		baselineText:           baseline,
		adopted:                res.Adopted(),
		composed:               res.Adopted() && finalText != baseline,
		usedBaseline:           !res.Adopted() || finalText == baseline,
		degraded:               res.Degraded(),
		degradedExplicitIntent: res.Degraded() && hasExplicitIntent && (!isIM || strings.TrimSpace(baseline) == ""),
		candidateHash:          outboundreceipt.HashPayload(res.CandidateText()),
		preSendWarnings:        warnings,
		deterministicWarnings:  detWarnings,
		rendererVersion:        rendererVer,
		canonicalPayloadHash:   visiblewrite.CanonicalPayloadHash(frozenEnv),
		outcome:                oc,
		hookGuardCodes:         res.GuardCodes(),
	}
}

func enforceBaselineDeterministicWarnings(env visiblewrite.Envelope, req AsyncPublishRequest, baseline string) []string {
	if req.mode != outboundcompose.ModeEnforce || req.Verbatim() || req.UserEdited() || req.intent == nil {
		return nil
	}
	if env.Channel() != visiblewrite.ChannelIM || outboundcompose.IsDocSurface(*req.intent, env) {
		return nil
	}
	if strings.TrimSpace(baseline) == "" {
		return nil
	}
	if !reqHasExplicitIntent(req) {
		if eligible, _ := outboundcompose.CheckEligibility(env, req.Verbatim(), req.UserEdited()); !eligible {
			return nil
		}
	}
	return outboundcompose.MissingRequiredRefWarnings(baseline, *req.intent)
}

// FallbackMissingRefWarnings returns deterministic missing-reference notice tokens for an eligible
// enforce-mode IM request when composition falls through directly to the prepared baseline (such as
// after a recoverable async reservation failure). Returns nil in ModeShadow, ModeOff, non-IM
// surfaces, or verbatim/user-edited requests.
func (c *Component) FallbackMissingRefWarnings(req AsyncPublishRequest) []string {
	if c == nil {
		return nil
	}
	prep := visiblewrite.PrepareEnvelope(req.envelope)
	return enforceBaselineDeterministicWarnings(req.envelope, req, prep.BaselineBody())
}

type nodeWriteBypassAuditParams struct {
	Command          string               `json:"command"`
	Method           string               `json:"method"`
	Path             string               `json:"path"`
	DocRef           string               `json:"doc_ref"`
	LetThrough       proto.LarkLetThrough `json:"let_through"`
	OutboundActionID string               `json:"outbound_action_id"`
}

// RecordNodeWriteBypassAudit inspects an observe-only Bash CLI write report and exposes direct
// CLI bypasses into ActionLedger's universal denominator without persisting any raw prose or disk
// ledger files. When rawParams carries a valid outbound_action_id whose existing ActionReceipt is
// covered by Core's primitive for the matching channel family, it settles PlatformSent (if pending)
// and returns (false, matchedActionID). Otherwise it records an uncovered_bypass receipt and
// returns (true, bypassActionID).
func (c *Component) RecordNodeWriteBypassAudit(rawParams json.RawMessage) (recorded bool, actionID string) {
	if c == nil || c.actionLedger == nil || len(rawParams) == 0 {
		return false, ""
	}
	var p nodeWriteBypassAuditParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return false, ""
	}
	if p.LetThrough.Kind != proto.LarkThroughObserve {
		return false, ""
	}
	method := strings.ToUpper(strings.TrimSpace(p.Method))
	if method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch {
		return false, ""
	}
	channel, ok := classifyNodeObserveBypassChannel(p.Command, method, p.Path)
	if !ok {
		return false, ""
	}
	if aid := outboundvoice.NormalizeOutboundEventID(p.OutboundActionID); aid != "" {
		var targetHash string
		if channel == "doc" {
			docRef := p.DocRef
			if docRef == "" {
				if extracted, _, _, isComment, found := extractNodeLarkDocEvent(rawParams); found && !isComment {
					docRef = extracted
				}
			}
			targetHash = hashDocTargetForClaim(docRef)
		}
		if c.actionLedger.ClaimCLIObserveTarget(aid, channel == "doc", targetHash, func(recCh string) bool {
			return actionReceiptChannelMatches(recCh, channel)
		}) {
			return false, aid
		}
	}
	bypassID := c.actionLedger.RecordUncoveredBypass("", channel, "bash_cli", outboundreceipt.AudienceExternalHuman, "", "")
	return true, bypassID
}

// hashDocTargetForClaim produces a zero-PII normalized target hash for doc action_id binding.
// Legacy /docs/ and modern /docx/ aliases fold onto one canonical feishu:docx/<tok> namespace so
// mixed URL/flag/API block writes for the same document share one hash. Wiki node URLs/keys are
// excluded because a wiki node token differs from its underlying docx token.
func hashDocTargetForClaim(raw string) string {
	key := normalizeRouteDocRef(raw, "docx")
	if key == "" || strings.HasPrefix(key, "feishu:wiki/") {
		return ""
	}
	if tok, ok := strings.CutPrefix(key, "feishu:docs/"); ok {
		key = "feishu:docx/" + tok
	}
	return HashDocKey32(key)
}

func classifyNodeObserveBypassChannel(command, method, rawPath string) (string, bool) {
	if len(rawPath) > 512 {
		return "", false
	}
	beforeQuery, _, _ := strings.Cut(rawPath, "?")
	if strings.ContainsAny(beforeQuery, " \t") {
		return "", false
	}
	segs, safe := parseSafeDocRouteSegments(rawPath)
	if !safe || len(segs) == 0 {
		return "", false
	}
	first := strings.ToLower(segs[0])
	switch first {
	case "open-apis":
		if len(segs) < 3 || !isSafeObserveVersionSegment(segs[2]) {
			return "", false
		}
		second := strings.ToLower(segs[1])
		switch second {
		case "docx", "doc":
			if isNodeDocCommentPath(segs) {
				return "", false
			}
			if len(segs) >= 6 && strings.EqualFold(segs[3], "documents") &&
				strings.EqualFold(segs[4], "blocks") && strings.EqualFold(segs[5], "convert") {
				return "", false
			}
			if len(segs) >= 4 {
				switch strings.ToLower(segs[3]) {
				case "convert", "share", "search", "export", "permissions", "download":
					return "", false
				}
			}
			return "doc", true
		case "im":
			if !strings.EqualFold(strings.TrimSpace(command), "lark-cli") || len(segs) < 4 || !strings.EqualFold(segs[3], "messages") {
				return "", false
			}
			for _, seg := range segs[4:] {
				if strings.EqualFold(seg, "reactions") || strings.EqualFold(seg, "read_users") {
					return "", false
				}
			}
			if len(segs) == 4 {
				return "im", true
			}
			if len(segs) == 5 && (method == http.MethodPut || method == http.MethodPatch) && segs[4] == "_" {
				return "im", true
			}
			if len(segs) == 6 && segs[4] == "_" && (strings.EqualFold(segs[5], "reply") || strings.EqualFold(segs[5], "replies")) {
				return "im", true
			}
		}
	case "docs", "docx":
		if !isLarkOrFeishuCommand(command) || len(segs) < 2 || isNodeDocCommentPath(segs) {
			return "", false
		}
		if strings.EqualFold(segs[1], "+create") || strings.EqualFold(segs[1], "+update") ||
			strings.EqualFold(segs[1], "+block-replace") || strings.EqualFold(segs[1], "+block_replace") ||
			strings.EqualFold(segs[1], "create") || (!isLarkDocReservedSegment(segs[1]) && cleanDocToken(segs[1]) != "") {
			return "doc", true
		}
	case "documents":
		if isNodeDocCommentPath(segs) {
			return "", false
		}
		if len(segs) >= 2 {
			switch strings.ToLower(segs[1]) {
			case "export", "permissions", "download":
				return "", false
			}
		}
		return "doc", true
	case "im":
		if !strings.EqualFold(strings.TrimSpace(command), "lark-cli") {
			return "", false
		}
		if len(segs) == 2 && (strings.EqualFold(segs[1], "+messages-send") ||
			strings.EqualFold(segs[1], "+messages-reply") ||
			strings.EqualFold(segs[1], "+messages-edit")) {
			return "im", true
		}
		if len(segs) == 3 && strings.EqualFold(segs[1], "messages") &&
			(strings.EqualFold(segs[2], "create") ||
				strings.EqualFold(segs[2], "patch") ||
				strings.EqualFold(segs[2], "forward")) {
			return "im", true
		}
	}
	return "", false
}

func isSafeObserveVersionSegment(seg string) bool {
	if len(seg) < 2 || len(seg) > 8 || (seg[0] != 'v' && seg[0] != 'V') {
		return false
	}
	for i := 1; i < len(seg); i++ {
		if seg[i] < '0' || seg[i] > '9' {
			return false
		}
	}
	return true
}

func actionReceiptChannelMatches(recChannel, observeChannel string) bool {
	rec := strings.ToLower(strings.TrimSpace(recChannel))
	if rec == "" {
		return false
	}
	switch observeChannel {
	case "doc":
		return rec == "doc" || HookChannel(rec) == outboundhookwire.ChannelDocument
	case "im":
		if rec == "doc" || HookChannel(rec) == outboundhookwire.ChannelDocument {
			return false
		}
		return rec == "im" || strings.Contains(rec, "lark") || strings.Contains(rec, "feishu")
	default:
		return false
	}
}
