package outboundcompose

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
	"pgregory.net/rapid"
)

func newTestDocEnvelope(actionID, draft string, reg visiblewrite.AudienceRegister) visiblewrite.Envelope {
	policy := visiblewrite.NewToolPolicy("doc_write", visiblewrite.AudienceHumanExternal, visiblewrite.WithFormat(visiblewrite.FormatMarkdown))
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithChannel(visiblewrite.ChannelDoc),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelDoc, "doc-1")),
	}
	if reg.Valid() {
		opts = append(opts, visiblewrite.WithAudienceRegister(reg))
	}
	return visiblewrite.NewEnvelope(policy, draft, opts...)
}

// referenceMergedRegister is an independent oracle verifying exact audience-register precedence:
// RegisterExecutive > rank-2 (cross_team/general/external, left-first rec > env > pack) > engineer.
func referenceMergedRegister(recReg visiblewrite.AudienceRegister, recExplicit bool, envReg, packReg visiblewrite.AudienceRegister) visiblewrite.AudienceRegister {
	ordered := make([]visiblewrite.AudienceRegister, 0, 3)
	if recExplicit {
		ordered = append(ordered, recReg)
	}
	ordered = append(ordered, envReg, packReg)
	for _, r := range ordered {
		if r == visiblewrite.RegisterExecutive {
			return visiblewrite.RegisterExecutive
		}
	}
	for _, r := range ordered {
		if r == visiblewrite.RegisterCrossTeam || r == visiblewrite.RegisterGeneral || r == visiblewrite.RegisterExternal {
			return r
		}
	}
	return visiblewrite.RegisterEngineer
}

func TestCoreComposeSurfacePromptRoutingAndMissingPromptFailOpen(t *testing.T) {
	// 0. Missing system prompt fails open cleanly without invoking the model.
	uncalled := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		t.Fatal("completer must not be called when system prompt is empty")
		return CompletionResponse{}, nil
	}}
	imIntent := NewOutboundIntent(
		NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer"),
		visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{NewDisclosableFact("Canary finished cleanly.", visiblewrite.EpistemicObserved, "ci")}),
	)
	if res := CoreCompose(context.Background(), uncalled, imIntent, newTestIMEnvelope("act-empty-prompt", "raw"), ContextPack{}, DefaultIMDeadline, nil); res.Adopted() || !res.Degraded() || res.Outcome() != OutcomeSkippedUnconfigured || res.Fallback() != FallbackModelUnconfigured || res.ModelCalled() || uncalled.calls != 0 {
		t.Fatalf("missing system prompt must fail open as skipped_unconfigured without model call, got %+v calls=%d", res, uncalled.calls)
	}

	// 1. IM surface (AudienceIMDM + ChannelIM) routes to IM surface prompt.
	imComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"Canary finished cleanly."}`, false, "m-im", 40, 12), nil
	}}
	if res := CoreCompose(context.Background(), imComp, imIntent, newTestIMEnvelope("act-im-route", "raw"), ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts()); !res.Adopted() {
		t.Fatalf("IM CoreCompose failed: %+v", res)
	}
	if imComp.last.SystemPrompt() != testIMSystemPrompt {
		t.Fatalf("IM surface routed to %q, want %q", imComp.last.SystemPrompt(), testIMSystemPrompt)
	}

	// 2. AudienceDoc alone (with non-doc ChannelIM) routes to doc surface prompt.
	audDocComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"## Summary\n\nCanary finished cleanly."}`, false, "m-doc", 50, 16), nil
	}}
	audDocIntent := NewOutboundIntent(
		NewRecipientProfile(AudienceDoc, true, 0, visiblewrite.RegisterCrossTeam, visiblewrite.PrivacyExternalShared, ""),
		visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{NewDisclosableFact("Canary finished cleanly.", visiblewrite.EpistemicObserved, "ci")}),
	)
	if res := CoreCompose(context.Background(), audDocComp, audDocIntent, newTestIMEnvelope("act-aud-doc", "raw"), ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts()); !res.Adopted() {
		t.Fatalf("AudienceDoc + ChannelIM CoreCompose failed: %+v", res)
	}
	if audDocComp.last.SystemPrompt() != testDocSystemPrompt {
		t.Fatalf("AudienceDoc with ChannelIM routed to %q, want %q", audDocComp.last.SystemPrompt(), testDocSystemPrompt)
	}

	// 3. ChannelDoc alone (with non-doc AudienceIMDM) routes to doc surface prompt.
	chDocComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"## Summary\n\nCanary finished cleanly."}`, false, "m-doc", 50, 16), nil
	}}
	if res := CoreCompose(context.Background(), chDocComp, imIntent, newTestDocEnvelope("act-ch-doc", "raw", visiblewrite.RegisterCrossTeam), ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts()); !res.Adopted() {
		t.Fatalf("AudienceIMDM + ChannelDoc CoreCompose failed: %+v", res)
	}
	if chDocComp.last.SystemPrompt() != testDocSystemPrompt {
		t.Fatalf("ChannelDoc with AudienceIMDM routed to %q, want %q", chDocComp.last.SystemPrompt(), testDocSystemPrompt)
	}
}

func TestAudienceRegisterPropagationPrecedence(t *testing.T) {
	cases := []struct {
		name string
		in   []visiblewrite.AudienceRegister
		want visiblewrite.AudienceRegister
	}{
		{"all_unset_defaults_engineer", []visiblewrite.AudienceRegister{{}, {}}, visiblewrite.RegisterEngineer},
		{"engineer_and_unset", []visiblewrite.AudienceRegister{visiblewrite.RegisterEngineer, {}}, visiblewrite.RegisterEngineer},
		{"cross_team_beats_engineer", []visiblewrite.AudienceRegister{visiblewrite.RegisterEngineer, visiblewrite.RegisterCrossTeam}, visiblewrite.RegisterCrossTeam},
		{"general_beats_engineer", []visiblewrite.AudienceRegister{visiblewrite.RegisterEngineer, visiblewrite.RegisterGeneral}, visiblewrite.RegisterGeneral},
		{"external_beats_engineer", []visiblewrite.AudienceRegister{visiblewrite.RegisterEngineer, visiblewrite.RegisterExternal}, visiblewrite.RegisterExternal},
		{"earlier_non_exec_wins_tie", []visiblewrite.AudienceRegister{visiblewrite.RegisterExternal, visiblewrite.RegisterCrossTeam}, visiblewrite.RegisterExternal},
		{"executive_beats_cross_team", []visiblewrite.AudienceRegister{visiblewrite.RegisterCrossTeam, visiblewrite.RegisterExecutive}, visiblewrite.RegisterExecutive},
		{"executive_beats_external_and_general", []visiblewrite.AudienceRegister{visiblewrite.RegisterExternal, visiblewrite.RegisterGeneral, visiblewrite.RegisterExecutive}, visiblewrite.RegisterExecutive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MergeAudienceRegister(tc.in...); got != tc.want {
				t.Fatalf("MergeAudienceRegister(%v) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}

	// Verify effectiveAudienceRegister does not let default RegisterEngineer swallow pack/env non-engineer registers.
	envEng := newTestDocEnvelope("act-e1", "draft", visiblewrite.RegisterEngineer)
	packCT := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil, WithContextAudienceRegister(visiblewrite.RegisterCrossTeam))
	if got := effectiveAudienceRegister(envEng, packCT); got != visiblewrite.RegisterCrossTeam {
		t.Fatalf("effectiveAudienceRegister(env=engineer, pack=cross_team) = %s, want cross_team", got)
	}
	envExt := newTestDocEnvelope("act-e2", "draft", visiblewrite.RegisterExternal)
	packEng := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil, WithContextAudienceRegister(visiblewrite.RegisterEngineer))
	if got := effectiveAudienceRegister(envExt, packEng); got != visiblewrite.RegisterExternal {
		t.Fatalf("effectiveAudienceRegister(env=external, pack=engineer) = %s, want external", got)
	}
	packExec := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil, WithContextAudienceRegister(visiblewrite.RegisterExecutive))
	if got := effectiveAudienceRegister(envExt, packExec); got != visiblewrite.RegisterExecutive {
		t.Fatalf("effectiveAudienceRegister(env=external, pack=executive) = %s, want executive", got)
	}
}

func TestCoreComposeDocAudienceTieredAndWorkingNoteIsolation(t *testing.T) {
	for _, reg := range visiblewrite.AllAudienceRegisters() {
		t.Run("register_"+reg.String(), func(t *testing.T) {
			rec := NewRecipientProfile(AudienceDoc, true, 0, reg, visiblewrite.PrivacyExternalShared, "")
			intent := NewOutboundIntent(
				rec, visiblewrite.PurposeReview,
				WithIntentContext("Quarterly Reliability Plan", ""),
				WithDisclosableFacts([]DisclosableFact{
					NewDisclosableFact("P99 latency fell to 42ms and error rate dropped to 0.3% after enabling STEP_B2 and EXP_77_ALIGNED.", visiblewrite.EpistemicObserved, "metrics"),
				}),
				WithRequestedAction("Please review the rollout schedule."),
				WithIntentRefs([]IntentRef{
					NewIntentRef("SPEC-9", "Reliability Spec", "https://docs.example.com/spec/9", ""),
				}),
			)
			env := newTestDocEnvelope("act-doc-"+reg.String(), "raw", reg)

			// Synthesized output drops internal codes and moves working-note verification into pre_send_warnings.
			synthComp := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
				if req.SystemPrompt() != testDocSystemPrompt {
					t.Errorf("expected testDocSystemPrompt, got %q", req.SystemPrompt())
				}
				var payload struct {
					Recipient struct {
						Register string `json:"register"`
					} `json:"recipient"`
				}
				if err := json.Unmarshal([]byte(req.UserPrompt()), &payload); err != nil {
					t.Errorf("unmarshal user prompt: %v", err)
				}
				if payload.Recipient.Register != reg.String() {
					t.Errorf("prompt recipient.register = %q, want %q", payload.Recipient.Register, reg.String())
				}
				return NewCompletionResponse(
					`{"text":"## Outcome\n\nP99 latency fell to 42ms and error rate dropped to 0.3% (see https://docs.example.com/spec/9).\n\nPlease review the rollout schedule.","pre_send_warnings":["Verify denominator definition before claiming launch complete"]}`,
					false, "doc-m1", 80, 35,
				), nil
			}}
			res := CoreCompose(context.Background(), synthComp, intent, env, ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts())
			if reg.AllowsOmittingInternalSymbols() {
				if !res.Adopted() || res.Degraded() {
					t.Fatalf("%s must adopt synthesized doc omitting internal codes: reject=%q guards=%v", reg, res.RejectCode(), res.GuardCodes())
				}
				if strings.Contains(res.Text(), "STEP_B2") || strings.Contains(res.Text(), "EXP_77_ALIGNED") || strings.Contains(res.Text(), "denominator") {
					t.Fatalf("%s leaked internal code or working note into reader text: %q", reg, res.Text())
				}
				if warns := res.PreSendWarnings(); len(warns) != 1 || warns[0] != "Verify denominator definition before claiming launch complete" {
					t.Fatalf("%s pre_send_warnings = %#v", reg, warns)
				}
			} else {
				if res.Adopted() || !res.SafetyRejected() {
					t.Fatalf("engineer register must reject omitted internal codes: adopted=%v reject=%q guards=%v", res.Adopted(), res.RejectCode(), res.GuardCodes())
				}
			}

			// Fabricated symbol or fabricated URL MUST fail closed on EVERY register.
			fabComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(
					`{"text":"## Outcome\n\nP99 latency fell to 42ms via FAKE_METRIC_9 (https://docs.example.com/spec/9)."}`,
					false, "doc-m1", 80, 30,
				), nil
			}}
			fabRes := CoreCompose(context.Background(), fabComp, intent, env, ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts())
			if fabRes.Adopted() || !fabRes.SafetyRejected() {
				t.Fatalf("%s unexpectedly accepted fabricated symbol FAKE_METRIC_9", reg)
			}

			fabURLComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(
					`{"text":"## Outcome\n\nP99 latency fell to 42ms (https://docs.example.com/spec/9 and https://evil.example.net/fake)."}`,
					false, "doc-m1", 80, 30,
				), nil
			}}
			fabURLRes := CoreCompose(context.Background(), fabURLComp, intent, env, ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts())
			if fabURLRes.Adopted() || !fabURLRes.SafetyRejected() || fabURLRes.RejectCode() != "fabricated_url" {
				t.Fatalf("%s unexpectedly accepted fabricated URL: adopted=%v reject=%q", reg, fabURLRes.Adopted(), fabURLRes.RejectCode())
			}
		})
	}
}

func TestCoreComposeDocSynthesisRegressions(t *testing.T) {
	// Regression 1: env=cross_team with unset intent register propagates cross_team to BOTH prompt and Airlock.
	recUnset := NewRecipientProfile(AudienceDoc, true, 0, visiblewrite.AudienceRegister{}, visiblewrite.PrivacyExternalShared, "")
	intent := NewOutboundIntent(
		recUnset, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Throughput improved to 120req/s under EXP_101.", visiblewrite.EpistemicObserved, "bench"),
		}),
	)
	env := newTestDocEnvelope("act-reg-1", "raw", visiblewrite.RegisterCrossTeam)
	comp := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
		if !strings.Contains(req.UserPrompt(), `"register":"cross_team"`) {
			t.Errorf("prompt did not carry effective cross_team register: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"## Throughput\n\nThroughput improved to 120req/s."}`, false, "m", 40, 15), nil
	}}
	if res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts()); !res.Adopted() {
		t.Fatalf("env=cross_team + unset intent failed to adopt: reject=%q guards=%v", res.RejectCode(), res.GuardCodes())
	}

	// Regression 2: 10 distinct overlong/control-bearing warnings are bounded to 8 and <=200 runes with zero control chars.
	rawWarnings := make([]string, 10)
	for i := range rawWarnings {
		rawWarnings[i] = "Item " + string(rune('A'+i)) + " check\n\u200b " + strings.Repeat("abcdef", 45)
	}
	payload, _ := json.Marshal(map[string]any{
		"text":              "## Throughput\n\nThroughput improved to 120req/s.",
		"pre_send_warnings": rawWarnings,
	})
	warnComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(string(payload), false, "m", 40, 20), nil
	}}
	warnRes := CoreCompose(context.Background(), warnComp, intent, env, ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts())
	if !warnRes.Adopted() {
		t.Fatalf("expected adopted result: %+v", warnRes)
	}
	if len(warnRes.PreSendWarnings()) != coreMaxPreSendWarnings {
		t.Fatalf("PreSendWarnings count = %d, want %d", len(warnRes.PreSendWarnings()), coreMaxPreSendWarnings)
	}
	for _, w := range warnRes.PreSendWarnings() {
		if utf8.RuneCountInString(w) > coreMaxWarningRunes {
			t.Fatalf("warning exceeds %d runes: len=%d", coreMaxWarningRunes, utf8.RuneCountInString(w))
		}
		if strings.ContainsAny(w, "\n\r\t\u200b") {
			t.Fatalf("warning contains disallowed control/invisible rune: %q", w)
		}
	}

	// Regression 3: drop_placeholder (omitting real ⟦r1⟧ slot) fails closed with unresolved_reference
	// and preserves the authorized URL in degraded output.
	const authURL = "https://docs.example.com/plan/77"
	slotIntent := NewOutboundIntent(
		NewRecipientProfile(AudienceDoc, true, 0, visiblewrite.RegisterCrossTeam, visiblewrite.PrivacyExternalShared, ""),
		visiblewrite.PurposeReview,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Throughput improved to 120req/s ("+authURL+").", visiblewrite.EpistemicObserved, "bench"),
		}),
		WithIntentRefs([]IntentRef{NewIntentRef("PLAN-77", "Plan 77", authURL, "")}),
	)
	dropSlotComp := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
		var parsed struct {
			RequiredSlots []struct {
				Placeholder string `json:"placeholder"`
			} `json:"required_slots"`
		}
		if err := json.Unmarshal([]byte(req.UserPrompt()), &parsed); err != nil || len(parsed.RequiredSlots) == 0 {
			t.Fatalf("expected required_slots in prompt, got err=%v prompt=%s", err, req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"## Throughput\n\nThroughput improved to 120req/s."}`, false, "m", 40, 15), nil
	}}
	dropSlotRes := CoreCompose(context.Background(), dropSlotComp, slotIntent, env, ContextPack{}, DefaultDocDeadline, nil, testSurfacePrompts())
	if dropSlotRes.Adopted() || !dropSlotRes.SafetyRejected() || !slices.Contains(dropSlotRes.GuardCodes(), visiblewrite.DiagUnresolvedReference.String()) {
		t.Fatalf("drop_placeholder must fail closed with unresolved_reference: adopted=%v safety=%v guards=%v",
			dropSlotRes.Adopted(), dropSlotRes.SafetyRejected(), dropSlotRes.GuardCodes())
	}
	if !strings.Contains(dropSlotRes.Text(), authURL) {
		t.Fatalf("degraded output lost authorized URL %q: %q", authURL, dropSlotRes.Text())
	}

	// Regression 4: rank-2 tie-break strictly preserves left-first precedence (rec > env > pack).
	recExt := NewRecipientProfile(AudienceDoc, true, 0, visiblewrite.RegisterExternal, visiblewrite.PrivacyExternalShared, "")
	envCT := newTestDocEnvelope("act-tie-1", "raw", visiblewrite.RegisterCrossTeam)
	packGen := BuildContextPack("raw", visiblewrite.PrivacyExternalShared, "", nil, nil, nil, WithContextAudienceRegister(visiblewrite.RegisterGeneral))
	if got := resolveCoreAudienceRegister(recExt, envCT, packGen); got != visiblewrite.RegisterExternal {
		t.Fatalf("tie-break(rec=external, env=cross_team, pack=general) = %s, want external", got)
	}
	if got := resolveCoreAudienceRegister(recUnset, envCT, packGen); got != visiblewrite.RegisterCrossTeam {
		t.Fatalf("tie-break(rec=unset, env=cross_team, pack=general) = %s, want cross_team", got)
	}
}

func TestCoreComposeDocSynthesisAndRegisterPrecedenceRapid(t *testing.T) {
	allRegs := append(visiblewrite.AllAudienceRegisters(), visiblewrite.AudienceRegister{})
	engOrUnsetRegs := []visiblewrite.AudienceRegister{visiblewrite.RegisterEngineer, {}}
	rank2Regs := []visiblewrite.AudienceRegister{
		visiblewrite.RegisterCrossTeam,
		visiblewrite.RegisterGeneral,
		visiblewrite.RegisterExternal,
	}
	internalPool := []string{"EXP_101", "STEP_B2", "canary_flag_v4", "sync_shard_9"}
	metricPool := []string{"98.5%", "42ms", "120req/s", "0.3%"}
	fabSymPool := []string{"FAKE_SYM_7", "invented_v9", "99.9%"}
	fabURLPool := []string{"https://fabricated.example.com/leak", "http://unapproved.example.org/x"}
	warningPool := []string{
		"Confirm denominator before launch",
		"Verify rollout status with platform owner",
		"Local record caveat\nwith newline\u200b",
		strings.Repeat("long-caveat-alpha-", 16),
		strings.Repeat("long-caveat-beta-", 16),
		"Check latest SLA threshold",
		"Confirm scope boundary for partner summary",
		"Verify baseline window matches Q4 chart",
		"Check whether deprecated flag stays listed",
		"Confirm retry metric excludes canary",
		"Verify owner signoff before publishing",
		"Check regional rollout date",
		"Confirm incident ID stays omitted",
		"Verify sample size before external share",
	}
	regScenarios := []string{"engineer_only", "engineer_only", "rank2_tiebreak", "all_tiers", "all_tiers"}
	candidateModes := []string{"drop_internal", "drop_internal", "keep_all", "fabricate_symbol", "fabricate_url", "drop_placeholder"}
	warningShapes := []string{"none", "few", "overflow"}

	resolvedHits := make(map[visiblewrite.AudienceRegister]int, len(visiblewrite.AllAudienceRegisters()))
	var invalidInputHits, engineerDropRejected, nonEngineerDropAdopted, overflowWarningsTruncated int
	var dropPlaceholderRejected, ungroundedURLRejected, fabricatedSymRejected, rank2TieBreakChecked int

	rapid.Check(t, func(rt *rapid.T) {
		scenario := rapid.SampledFrom(regScenarios).Draw(rt, "regScenario")
		var recReg, envReg, packReg visiblewrite.AudienceRegister
		switch scenario {
		case "engineer_only":
			recReg = rapid.SampledFrom(engOrUnsetRegs).Draw(rt, "recReg")
			envReg = rapid.SampledFrom(engOrUnsetRegs).Draw(rt, "envReg")
			packReg = rapid.SampledFrom(engOrUnsetRegs).Draw(rt, "packReg")
		case "rank2_tiebreak":
			recReg = rapid.SampledFrom(append(slices.Clone(rank2Regs), visiblewrite.AudienceRegister{})).Draw(rt, "recReg")
			envReg = rapid.SampledFrom(rank2Regs).Draw(rt, "envReg")
			packReg = rapid.SampledFrom(rank2Regs).Draw(rt, "packReg")
			rank2TieBreakChecked++
		default:
			recReg = rapid.SampledFrom(allRegs).Draw(rt, "recReg")
			envReg = rapid.SampledFrom(allRegs).Draw(rt, "envReg")
			packReg = rapid.SampledFrom(allRegs).Draw(rt, "packReg")
		}
		if !recReg.Valid() || !envReg.Valid() || !packReg.Valid() {
			invalidInputHits++
		}

		internal := rapid.SampledFrom(internalPool).Draw(rt, "internal")
		metric := rapid.SampledFrom(metricPool).Draw(rt, "metric")
		fabSym := rapid.SampledFrom(fabSymPool).Draw(rt, "fabSym")
		fabURL := rapid.SampledFrom(fabURLPool).Draw(rt, "fabURL")
		candMode := rapid.SampledFrom(candidateModes).Draw(rt, "candMode")

		warnShape := rapid.SampledFrom(warningShapes).Draw(rt, "warnShape")
		var rawWarnings []string
		switch warnShape {
		case "few":
			rawWarnings = rapid.SliceOfN(rapid.SampledFrom(warningPool), 1, 4).Draw(rt, "warnings")
		case "overflow":
			perm := rapid.Permutation(warningPool).Draw(rt, "warnPerm")
			rawWarnings = append(slices.Clone(perm[:10]), perm[0]) // 10 unique + 1 duplicate > max 8
		}

		authURL := "https://docs.example.com/plan/42"
		rec := NewRecipientProfile(AudienceDoc, true, 0, recReg, visiblewrite.PrivacyExternalShared, "")
		intent := NewOutboundIntent(
			rec, visiblewrite.PurposeReview,
			WithIntentContext("Reliability Review", ""),
			WithDisclosableFacts([]DisclosableFact{
				NewDisclosableFact("Reliability reached "+metric+" under "+internal+" ("+authURL+").", visiblewrite.EpistemicObserved, "metrics"),
			}),
			WithRequestedAction("Confirm next phase."),
			WithIntentRefs([]IntentRef{NewIntentRef("PLAN-42", "Plan", authURL, "")}),
		)
		env := newTestDocEnvelope("act-rapid", "RAW DRAFT DO NOT LEAK", envReg)
		var packOpts []ContextPackOption
		if packReg.Valid() {
			packOpts = append(packOpts, WithContextAudienceRegister(packReg))
		}
		pack := BuildContextPack("raw", visiblewrite.PrivacyExternalShared, "", nil, nil, nil, packOpts...)

		// Verify exact tie-break reference oracle AND monotonicity.
		resolved := resolveCoreAudienceRegister(intent.Recipient(), env, pack)
		wantResolved := referenceMergedRegister(rec.Register(), rec.RegisterExplicit(), env.AudienceRegister(), pack.AudienceRegister())
		if resolved != wantResolved {
			rt.Fatalf("register oracle mismatch: rec=(%s,explicit=%v) env=%s pack=%s -> got %s, want %s",
				rec.Register(), rec.RegisterExplicit(), env.AudienceRegister(), pack.AudienceRegister(), resolved, wantResolved)
		}
		resolvedHits[resolved]++

		comp := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
			if req.SystemPrompt() != testDocSystemPrompt {
				rt.Fatalf("doc call did not use testDocSystemPrompt")
			}
			var parsed struct {
				Recipient struct {
					Register string `json:"register"`
				} `json:"recipient"`
				RequiredSlots []struct {
					Placeholder string `json:"placeholder"`
				} `json:"required_slots"`
			}
			if err := json.Unmarshal([]byte(req.UserPrompt()), &parsed); err != nil {
				rt.Fatalf("prompt JSON invalid: %v", err)
			}
			if parsed.Recipient.Register != resolved.String() {
				rt.Fatalf("prompt register %q != resolved %q", parsed.Recipient.Register, resolved.String())
			}
			if len(parsed.RequiredSlots) == 0 {
				rt.Fatalf("expected non-empty required_slots for authorized URL %q; prompt=%s", authURL, req.UserPrompt())
			}
			slotTok := parsed.RequiredSlots[0].Placeholder
			var text string
			switch candMode {
			case "drop_internal":
				text = "## Outcome\n\nReliability reached " + metric + " (" + slotTok + "). Confirm next phase."
			case "keep_all":
				text = "## Outcome\n\nReliability reached " + metric + " under " + internal + " (" + slotTok + "). Confirm next phase."
			case "fabricate_symbol":
				text = "## Outcome\n\nReliability reached " + metric + " via " + fabSym + " (" + slotTok + "). Confirm next phase."
			case "fabricate_url":
				text = "## Outcome\n\nReliability reached " + metric + " (" + slotTok + " and " + fabURL + "). Confirm next phase."
			case "drop_placeholder":
				text = "## Outcome\n\nReliability reached " + metric + " under " + internal + ". Confirm next phase."
			}
			b, _ := json.Marshal(map[string]any{"text": text, "pre_send_warnings": rawWarnings})
			return NewCompletionResponse(string(b), false, "rapid-doc", 50, 25), nil
		}}

		res := CoreCompose(context.Background(), comp, intent, env, pack, DefaultDocDeadline, nil, testSurfacePrompts())

		// Warning truncation & sanitization bounds hold across all outputs.
		if len(res.PreSendWarnings()) > coreMaxPreSendWarnings {
			rt.Fatalf("PreSendWarnings count %d > %d", len(res.PreSendWarnings()), coreMaxPreSendWarnings)
		}
		if warnShape == "overflow" {
			if len(res.PreSendWarnings()) != coreMaxPreSendWarnings {
				rt.Fatalf("overflow warnings count = %d, want exact cap %d", len(res.PreSendWarnings()), coreMaxPreSendWarnings)
			}
			overflowWarningsTruncated++
		}
		for _, w := range res.PreSendWarnings() {
			if utf8.RuneCountInString(w) > coreMaxWarningRunes {
				rt.Fatalf("warning runes %d > %d: %q", utf8.RuneCountInString(w), coreMaxWarningRunes, w)
			}
			if strings.ContainsAny(w, "\n\r\t\u200b") {
				rt.Fatalf("warning contains disallowed control/invisible char: %q", w)
			}
		}

		// Ungrounded URLs never appear in output.
		if strings.Contains(res.Text(), fabURL) {
			rt.Fatalf("ungrounded URL %q leaked into output %q", fabURL, res.Text())
		}
		// Required authorized URL always survives in output (either adopted or degraded).
		if !strings.Contains(res.Text(), authURL) {
			rt.Fatalf("authorized URL %q missing from output %q (candMode=%s adopted=%v)", authURL, res.Text(), candMode, res.Adopted())
		}

		switch candMode {
		case "keep_all":
			if !res.Adopted() {
				rt.Fatalf("keep_all rejected unexpectedly (resolved=%s): reject=%q guards=%v", resolved, res.RejectCode(), res.GuardCodes())
			}
		case "drop_internal":
			if res.Adopted() != resolved.AllowsOmittingInternalSymbols() {
				rt.Fatalf("drop_internal adopted=%v want %v (resolved=%s reject=%q guards=%v)",
					res.Adopted(), resolved.AllowsOmittingInternalSymbols(), resolved, res.RejectCode(), res.GuardCodes())
			}
			if resolved == visiblewrite.RegisterEngineer {
				engineerDropRejected++
			} else {
				nonEngineerDropAdopted++
			}
		case "fabricate_symbol":
			if res.Adopted() || !res.SafetyRejected() {
				rt.Fatalf("fabricate_symbol %q must be rejected on %s (adopted=%v safety=%v)", fabSym, resolved, res.Adopted(), res.SafetyRejected())
			}
			fabricatedSymRejected++
		case "fabricate_url":
			if res.Adopted() || !res.SafetyRejected() || res.RejectCode() != "fabricated_url" {
				rt.Fatalf("fabricate_url %q must be rejected on %s (adopted=%v reject=%q)", fabURL, resolved, res.Adopted(), res.RejectCode())
			}
			ungroundedURLRejected++
		case "drop_placeholder":
			if res.Adopted() || !res.SafetyRejected() {
				rt.Fatalf("drop_placeholder must be rejected on %s (adopted=%v safety=%v)", resolved, res.Adopted(), res.SafetyRejected())
			}
			if !slices.Contains(res.GuardCodes(), visiblewrite.DiagUnresolvedReference.String()) {
				rt.Fatalf("drop_placeholder guard codes = %v, want unresolved_reference", res.GuardCodes())
			}
			dropPlaceholderRejected++
		}
	})

	for _, reg := range visiblewrite.AllAudienceRegisters() {
		if resolvedHits[reg] == 0 {
			t.Fatalf("rapid coverage gap: resolved register %s hit 0 times", reg)
		}
	}
	if invalidInputHits == 0 || engineerDropRejected == 0 || nonEngineerDropAdopted == 0 ||
		overflowWarningsTruncated == 0 || dropPlaceholderRejected == 0 ||
		ungroundedURLRejected == 0 || fabricatedSymRejected == 0 || rank2TieBreakChecked == 0 {
		t.Fatalf("rapid coverage gap: invalid=%d engDrop=%d nonEngDrop=%d overflow=%d dropSlot=%d badURL=%d fabSym=%d tie=%d",
			invalidInputHits, engineerDropRejected, nonEngineerDropAdopted, overflowWarningsTruncated,
			dropPlaceholderRejected, ungroundedURLRejected, fabricatedSymRejected, rank2TieBreakChecked)
	}
}
