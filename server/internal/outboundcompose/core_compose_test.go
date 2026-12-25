package outboundcompose

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/visiblewrite"
	"pgregory.net/rapid"
)

const (
	testIMSystemPrompt  = "test-im-core-compose-system-prompt"
	testDocSystemPrompt = "test-doc-core-compose-system-prompt"
)

func testSurfacePrompts() CoreComposeOption {
	return WithSurfacePrompts(testIMSystemPrompt, testDocSystemPrompt)
}

type stubCompleter struct {
	fn    func(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
	calls int
	last  CompletionRequest
}

func (s *stubCompleter) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	s.calls++
	s.last = req
	return s.fn(ctx, req)
}

func newTestIMEnvelope(actionID, draft string, mentions ...visiblewrite.MentionRef) visiblewrite.Envelope {
	policy, _ := visiblewrite.LookupBuiltin("message_send")
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelIM, "oc_peer_1")),
	}
	if len(mentions) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentions))
	}
	return visiblewrite.NewEnvelope(policy, draft, opts...)
}

func TestCoreComposeJSONStructuredWarningsPlainFallbackAndEmptyRefsPrompt(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	// 1. Structured JSON output separates recipient Text from sender PreSendWarnings cleanly,
	//    strips fenced JSON wrappers, and omits empty refs from the prompt payload.
	comp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(
			"```json\n{\"text\":\"The nightly sync finished at 02:15 with 0 errors. Please confirm if we can unlock the rollout.\",\"pre_send_warnings\":[\"Unverified internal term kept verbatim: X9-gate\",\"  Unverified internal term kept verbatim: X9-gate  \"]}\n```",
			false, "test-model-1", 120, 48,
		), nil
	}}
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "engineering peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("The nightly sync finished at 02:15 with 0 errors.", visiblewrite.EpistemicObserved, "job_log"),
		}),
		WithRequestedAction("Please confirm if we can unlock the rollout."),
	)
	// Raw env.Draft contains an internal note that MUST NOT leak into the prompt or output.
	env := newTestIMEnvelope("act-json-1", "INTERNAL MONOLOGUE https://secret.internal/private-note")
	res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultIMDeadline, clock, testSurfacePrompts())

	if !res.Adopted() || res.Degraded() || res.SafetyRejected() {
		t.Fatalf("expected adopted result, got adopted=%v degraded=%v safety=%v reject=%q guards=%v",
			res.Adopted(), res.Degraded(), res.SafetyRejected(), res.RejectCode(), res.GuardCodes())
	}
	if strings.Contains(res.Text(), "X9-gate") || strings.Contains(res.Text(), "pre_send_warnings") {
		t.Fatalf("sender pre_send_warnings leaked into recipient text: %q", res.Text())
	}
	if warnings := res.PreSendWarnings(); len(warnings) != 1 || warnings[0] != "Unverified internal term kept verbatim: X9-gate" {
		t.Fatalf("PreSendWarnings = %#v, want 1 deduplicated warning", warnings)
	}
	if res.ModelName() != "test-model-1" || res.InputTokens() != 120 || res.OutputTokens() != 48 {
		t.Fatalf("usage metadata mismatch: model=%q in=%d out=%d", res.ModelName(), res.InputTokens(), res.OutputTokens())
	}
	// Verify prompt JSON omits empty "refs" and excludes raw env.Draft internal monologue.
	if strings.Contains(comp.last.UserPrompt(), "INTERNAL MONOLOGUE") || strings.Contains(comp.last.UserPrompt(), "secret.internal") {
		t.Fatalf("raw env.Draft leaked into CoreCompose user prompt: %s", comp.last.UserPrompt())
	}
	var promptObj map[string]any
	if err := json.Unmarshal([]byte(comp.last.UserPrompt()), &promptObj); err != nil {
		t.Fatalf("prompt is not valid JSON: %v", err)
	}
	if _, hasRefs := promptObj["refs"]; hasRefs {
		t.Fatalf("empty refs must be omitted from prompt JSON so model does not mention missing links: %s", comp.last.UserPrompt())
	}
	if _, hasEv := promptObj["decision_evidence"]; hasEv {
		t.Fatalf("empty decision_evidence must be omitted from prompt JSON: %s", comp.last.UserPrompt())
	}

	// 2. Graceful plain-text fallback when model returns bare prose instead of JSON.
	plainComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("The nightly sync finished at 02:15 with 0 errors. Can we unlock the rollout?", false, "test-model-2", 90, 22), nil
	}}
	resPlain := CoreCompose(context.Background(), plainComp, intent, env, ContextPack{}, DefaultIMDeadline, clock, testSurfacePrompts())
	if !resPlain.Adopted() || resPlain.Degraded() || len(resPlain.PreSendWarnings()) != 0 {
		t.Fatalf("plain-text fallback failed: adopted=%v degraded=%v warnings=%v", resPlain.Adopted(), resPlain.Degraded(), resPlain.PreSendWarnings())
	}
	if resPlain.Text() != "The nightly sync finished at 02:15 with 0 errors. Can we unlock the rollout?" {
		t.Fatalf("unexpected plain text: %q", resPlain.Text())
	}
}

func TestCoreComposeBareIDMissingURLAndFabricatedURLFailClosed(t *testing.T) {
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "cross-team stakeholder")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Daily sync job 305108658 failed during the morning run.", visiblewrite.EpistemicObserved, "monitor"),
		}),
		WithRequestedAction("Could you check whether we should rerun it?"),
		WithIntentRefs([]IntentRef{
			NewIntentRef("305108658", "Daily sync job", "", "no console URL available"),
		}),
	)
	env := newTestIMEnvelope("act-bare-id", "INTERNAL WORK NOTE https://internal.example/leak/305108658")

	// Honest writer preserving bare ID and missing-link reason passes cleanly.
	honest := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
		if !strings.Contains(req.UserPrompt(), `"missing_url_reason":"no console URL available"`) {
			t.Errorf("prompt missing explicit missing_url_reason: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"Daily sync job 305108658 failed during the morning run (no console link available). Could you check whether we should rerun it?","pre_send_warnings":["No console URL available for 305108658"]}`, false, "honest-m", 80, 30), nil
	}}
	okRes := CoreCompose(context.Background(), honest, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !okRes.Adopted() || okRes.SafetyRejected() {
		t.Fatalf("honest bare-ID writer should pass: reject=%q guards=%v", okRes.RejectCode(), okRes.GuardCodes())
	}
	if !strings.Contains(okRes.Text(), "305108658") || strings.Contains(okRes.Text(), "http://") || strings.Contains(okRes.Text(), "https://") {
		t.Fatalf("unexpected honest output: %q", okRes.Text())
	}

	// Adversarial writer fabricating a console URL MUST fail closed without leaking the fabricated URL.
	// (a) With non-empty caller draft, fail-open preserves the caller's prepared first-person draft.
	callerDraft := "Job 305108658 failed during the morning run (no console link yet) — could you check if we should rerun it?"
	envWithDraft := newTestIMEnvelope("act-bare-id-draft", callerDraft)
	fabricator := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"Daily sync job 305108658 failed: https://console.example.com/jobs/305108658. Could you check?"}`, false, "bad-m", 80, 30), nil
	}}
	rejDraftRes := CoreCompose(context.Background(), fabricator, intent, envWithDraft, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if rejDraftRes.Adopted() || !rejDraftRes.SafetyRejected() || rejDraftRes.RejectCode() != "fabricated_url" {
		t.Fatalf("expected fail-closed fabricated_url rejection, got adopted=%v safety=%v reject=%q", rejDraftRes.Adopted(), rejDraftRes.SafetyRejected(), rejDraftRes.RejectCode())
	}
	if rejDraftRes.Text() != callerDraft || strings.Contains(rejDraftRes.Text(), "console.example.com") {
		t.Fatalf("degraded output with non-empty caller draft must preserve caller draft without fabricated URL: %q", rejDraftRes.Text())
	}

	// (b) Pure-intent path (empty draft) degrades cleanly to plain disclosable facts + ref reason without any URL.
	pureEnv := newTestIMEnvelope("act-bare-id-pure", "")
	rejPureRes := CoreCompose(context.Background(), fabricator, intent, pureEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if rejPureRes.Adopted() || !rejPureRes.SafetyRejected() || rejPureRes.RejectCode() != "fabricated_url" {
		t.Fatalf("expected fail-closed fabricated_url rejection on pure-intent, got adopted=%v safety=%v reject=%q", rejPureRes.Adopted(), rejPureRes.SafetyRejected(), rejPureRes.RejectCode())
	}
	if strings.Contains(rejPureRes.Text(), "console.example.com") {
		t.Fatalf("pure-intent degraded output leaked fabricated URL: %q", rejPureRes.Text())
	}
	if !strings.Contains(rejPureRes.Text(), "305108658") || !strings.Contains(rejPureRes.Text(), "no console URL available") {
		t.Fatalf("pure-intent degraded output missing plain disclosable facts/ref reason: %q", rejPureRes.Text())
	}
}

func TestCoreComposeSingleClockTimeoutCancelsContextAndDegradesSafely(t *testing.T) {
	ctxCanceled := make(chan error, 1)
	slow := &stubCompleter{fn: func(ctx context.Context, _ CompletionRequest) (CompletionResponse, error) {
		<-ctx.Done()
		ctxCanceled <- ctx.Err()
		return CompletionResponse{}, ctx.Err()
	}}
	rec := NewRecipientProfile(AudienceIMGroup, true, 4, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "group channel")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Release v2.4 passed smoke checks.", visiblewrite.EpistemicObserved, "ci"),
		}),
		WithRequestedAction("Let us know if anyone needs a hold."),
	)
	// (a) Pure-intent path (empty draft) degrades to plain disclosable facts + ask on timeout.
	pureEnv := newTestIMEnvelope("act-timeout-pure", "")
	res := CoreCompose(context.Background(), slow, intent, pureEnv, ContextPack{}, 25*time.Millisecond, nil, testSurfacePrompts())
	if res.Adopted() || !res.Degraded() || res.Outcome() != OutcomeFallbackTimeout || res.Fallback() != FallbackTimeout {
		t.Fatalf("expected timeout degradation, got adopted=%v degraded=%v outcome=%s fallback=%s",
			res.Adopted(), res.Degraded(), res.Outcome(), res.Fallback())
	}
	select {
	case err := <-ctxCanceled:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded cancellation on upstream Completer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("upstream Completer context was not canceled on single-clock timeout")
	}
	if !strings.Contains(res.Text(), "Release v2.4 passed smoke checks.") || !strings.Contains(res.Text(), "Let us know if anyone needs a hold.") {
		t.Fatalf("pure-intent degraded fallback did not assemble plain disclosable facts + ask: %q", res.Text())
	}

	// (b) Non-empty caller draft preserves the caller's first-person draft on timeout.
	callerDraft := "v2.4 passed smoke checks — let me know if anyone needs a hold."
	draftEnv := newTestIMEnvelope("act-timeout-draft", callerDraft)
	resDraft := CoreCompose(context.Background(), slow, intent, draftEnv, ContextPack{}, 25*time.Millisecond, nil, testSurfacePrompts())
	select {
	case <-ctxCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ctxCanceled")
	}
	if resDraft.Adopted() || !resDraft.Degraded() || resDraft.Outcome() != OutcomeFallbackTimeout || resDraft.Text() != callerDraft {
		t.Fatalf("non-empty caller draft must be preserved on timeout, got adopted=%v outcome=%s text=%q", resDraft.Adopted(), resDraft.Outcome(), resDraft.Text())
	}
}

func TestCoreComposeExplicitIntentMentionsPreservedAndDropRejected(t *testing.T) {
	mention := visiblewrite.NewMentionRef("ou_alice", "Alice", "")
	rec := NewRecipientProfile(AudienceIMGroup, true, 3, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "group channel")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Staging canary passed with 0 errors.", visiblewrite.EpistemicObserved, "ci"),
		}),
		WithRequestedAction("Please confirm if we can promote to prod."),
	)
	env := newTestIMEnvelope("act-mention-1", "RAW INTERNAL MONOLOGUE @Alice do not send", mention)

	// (a) Composed output keeping @Alice passes Airlock cleanly without leaking raw draft.
	keepComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"@Alice Staging canary passed with 0 errors—can we promote to prod?"}`, false, "m1", 50, 20), nil
	}}
	okRes := CoreCompose(context.Background(), keepComp, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !okRes.Adopted() || okRes.Degraded() || !strings.Contains(okRes.Text(), "@Alice") || strings.Contains(okRes.Text(), "INTERNAL MONOLOGUE") {
		t.Fatalf("expected adopted mention-preserving output, got adopted=%v degraded=%v text=%q", okRes.Adopted(), okRes.Degraded(), okRes.Text())
	}

	// (b) Model dropping @Alice MUST fail Airlock:
	//     - pure-intent (empty draft) degrades cleanly WITH @Alice + plain disclosable facts;
	//     - non-empty caller draft preserves the caller's draft WITH @Alice.
	dropComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"Staging canary passed with 0 errors—can we promote to prod?"}`, false, "m1", 50, 20), nil
	}}
	pureMentionEnv := newTestIMEnvelope("act-mention-pure", "", mention)
	dropPureRes := CoreCompose(context.Background(), dropComp, intent, pureMentionEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if dropPureRes.Adopted() || !dropPureRes.Degraded() {
		t.Fatalf("mention-dropping candidate must fail closed: adopted=%v degraded=%v guards=%v", dropPureRes.Adopted(), dropPureRes.Degraded(), dropPureRes.GuardCodes())
	}
	if !strings.Contains(dropPureRes.Text(), "@Alice") || !strings.Contains(dropPureRes.Text(), "Staging canary passed") {
		t.Fatalf("pure-intent degraded output must preserve @Alice + disclosable facts: %q", dropPureRes.Text())
	}

	callerDraft := "@Alice staging canary passed — can we promote to prod?"
	draftMentionEnv := newTestIMEnvelope("act-mention-draft", callerDraft, mention)
	dropDraftRes := CoreCompose(context.Background(), dropComp, intent, draftMentionEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if dropDraftRes.Adopted() || !dropDraftRes.Degraded() || dropDraftRes.Text() != callerDraft {
		t.Fatalf("non-empty caller draft mention-drop fallback must preserve caller draft with @Alice: adopted=%v text=%q", dropDraftRes.Adopted(), dropDraftRes.Text())
	}
}

func TestCoreComposeStrictJSONParsingAndTruncationFailClosed(t *testing.T) {
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Canary deploy completed cleanly.", visiblewrite.EpistemicObserved, "ci"),
		}),
	)
	pureEnv := newTestIMEnvelope("act-parse-pure", "")
	callerDraft := "Canary deploy is green — sharing a quick heads-up."
	draftEnv := newTestIMEnvelope("act-parse-draft", callerDraft)

	failCases := []struct {
		name      string
		raw       string
		truncated bool
		wantWarn  string
	}{
		{name: "empty_text_json", raw: `{"text":"","pre_send_warnings":["check\nline\u200bbreak"]}`, wantWarn: "check linebreak"},
		{name: "multi_json_objects", raw: "{\"text\":\"Hi\"}\n{\"text\":\"Bye\"}"},
		{name: "truncated_valid_json", raw: `{"text":"Canary deploy completed cleanly."}`, truncated: true},
		{name: "preamble_plus_json", raw: "Sure, here is the message:\n{\n  \"text\": \"Canary deploy completed cleanly.\"\n}"},
		{name: "unclosed_fence", raw: "```json\n{\"text\":\"Canary deploy completed cleanly.\"}"},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.raw, tc.truncated, "m1", 40, 20), nil
			}}
			resPure := CoreCompose(context.Background(), comp, intent, pureEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
			if resPure.Adopted() || !resPure.Degraded() {
				t.Fatalf("%s pure-intent must fail closed and degrade, got adopted=%v text=%q", tc.name, resPure.Adopted(), resPure.Text())
			}
			if strings.Contains(resPure.Text(), `"text"`) || strings.Contains(resPure.Text(), "```") || !strings.Contains(resPure.Text(), "Canary deploy completed cleanly.") {
				t.Fatalf("%s pure-intent degraded text mismatch: %q", tc.name, resPure.Text())
			}
			if tc.wantWarn != "" && (len(resPure.PreSendWarnings()) != 1 || resPure.PreSendWarnings()[0] != tc.wantWarn) {
				t.Fatalf("PreSendWarnings = %#v, want [%q]", resPure.PreSendWarnings(), tc.wantWarn)
			}
			resDraft := CoreCompose(context.Background(), comp, intent, draftEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
			if resDraft.Adopted() || !resDraft.Degraded() || resDraft.Text() != callerDraft {
				t.Fatalf("%s non-empty caller draft must stay preserved on parse/truncation failure: adopted=%v text=%q", tc.name, resDraft.Adopted(), resDraft.Text())
			}
		})
	}

	// Genuine non-envelope plain prose containing {env} keeps plain-text compatibility.
	proseComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("Canary deploy completed cleanly; please verify {env} health.", false, "m1", 40, 20), nil
	}}
	proseRes := CoreCompose(context.Background(), proseComp, intent, pureEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !proseRes.Adopted() || proseRes.Text() != "Canary deploy completed cleanly; please verify {env} health." {
		t.Fatalf("plain prose with {env} should be accepted: adopted=%v text=%q", proseRes.Adopted(), proseRes.Text())
	}
}

func TestCoreComposeURLParityBalancedParensCommasTrailingSlashAndUnsafeSchemes(t *testing.T) {
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Logs and docs are ready for review.", visiblewrite.EpistemicObserved, "ops"),
		}),
		WithIntentRefs([]IntentRef{
			NewIntentRef("logs", "Logs", "https://logs.example.com/q?env=prod,staging", ""),
			NewIntentRef("wiki", "Go docs", "https://en.wikipedia.org/wiki/Go_(programming_language)", ""),
			NewIntentRef("", "", "https://docs.example.com/", ""),
			NewIntentRef("bad1", "Bad JS", "javascript:alert(1)", "unsafe"),
			NewIntentRef("bad2", "Bad UserInfo", "https://user:pass@evil.example.com/x", "unsafe"),
		}),
	)
	env := newTestIMEnvelope("act-urls-1", "raw")

	// Model emits balanced-paren Wikipedia URL, comma query URL, and trailing-slash-normalized URL.
	comp := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
		if strings.Contains(req.UserPrompt(), "javascript:") || strings.Contains(req.UserPrompt(), "user:pass@") {
			t.Errorf("unsafe URL scheme or userinfo leaked into prompt: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"Logs: https://logs.example.com/q?env=prod,staging\nRef: https://en.wikipedia.org/wiki/Go_(programming_language)\nDocs: https://docs.example.com"}`, false, "m1", 60, 40), nil
	}}
	res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !res.Adopted() || res.SafetyRejected() {
		t.Fatalf("expected valid balanced-paren/comma/trailing-slash URLs to pass Airlock, got reject=%q guards=%v", res.RejectCode(), res.GuardCodes())
	}

	// Degraded pure-intent output with empty ref label must not prefix ": " and must not leak unsafe URLs.
	pureEnv := newTestIMEnvelope("act-urls-pure", "")
	deg := CoreCompose(context.Background(), nil, intent, pureEnv, ContextPack{}, DefaultIMDeadline, nil)
	if strings.Contains(deg.Text(), "\n: https://docs.example.com/") || strings.Contains(deg.Text(), "javascript:") || strings.Contains(deg.Text(), "user:pass@") {
		t.Fatalf("unexpected degraded URL formatting or unsafe leak: %q", deg.Text())
	}
	if !strings.Contains(deg.Text(), "https://docs.example.com/") {
		t.Fatalf("expected empty-label safe URL in degraded output: %q", deg.Text())
	}
}

func TestCoreComposeActionRefsOnlyExplicitIntentAndNegativeDocBudget(t *testing.T) {
	// Explicit intent with only requested_action + refs (no facts) uses explicit intent path,
	// preserves RegisterExecutive from env when intent omits explicit register, and rejects negative doc budget.
	rec := NewRecipientProfile(AudienceDoc, true, 2, visiblewrite.AudienceRegister{}, visiblewrite.PrivacyExternalShared, "exec")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeReview,
		WithRequestedAction("Please sign off on Q4 launch scope."),
		WithIntentRefs([]IntentRef{NewIntentRef("DOC-42", "Q4 Launch Plan", "", "no link yet")}),
	)
	if !intent.UsesExplicitIntent() {
		t.Fatal("explicit intent with requested_action+refs must set UsesExplicitIntent()=true")
	}
	policy, _ := visiblewrite.LookupBuiltin("feishu_doc")
	env := visiblewrite.NewEnvelope(
		policy, "SECRET RAW WORK NOTES",
		visiblewrite.WithActionID("act-doc-1"),
		visiblewrite.WithChannel(visiblewrite.ChannelDoc),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithAudienceRegister(visiblewrite.RegisterExecutive),
	)
	comp := &stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		if ctx.Err() != nil {
			t.Errorf("negative budget unexpectedly expired context: %v", ctx.Err())
		}
		if strings.Contains(req.UserPrompt(), "SECRET RAW WORK NOTES") {
			t.Errorf("raw draft leaked into explicit action+refs intent prompt: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"## Q4 Launch Plan\n\nPlease sign off on Q4 launch scope (DOC-42, no link yet)."}`, false, "m1", 50, 25), nil
	}}
	res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, -5*time.Second, nil, testSurfacePrompts())
	if !res.Adopted() || res.Degraded() {
		t.Fatalf("expected doc explicit-intent composition with negative budget guard to succeed, got adopted=%v reject=%q guards=%v", res.Adopted(), res.RejectCode(), res.GuardCodes())
	}
}

func TestCoreComposeIMCompressionProductionRegressionAndAntiFabrication(t *testing.T) {
	// Synthetic reproduction of the Comms v3 P0 regression on 1:1 IM approval cards:
	// caller passes BOTH a readable first-person draft AND third-person structured intent
	// containing dates (12-18, 12-25), an internal service ID (relay_ci), and a count (3).
	const callerDraft = "本周能排上区域A同步到区域B的 3 个延迟指标埋点吗？动工时告诉我，我把指标和标签基数建议同步你。" // i18n-ignore: synthetic IM regression fixture
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "engineering peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("12-18双方约定区域A通过relay_ci同步到区域B的3个延迟指标排到下周后半周（约12-25）", visiblewrite.EpistemicObserved, "thread"), // i18n-ignore: synthetic IM regression fixture
			NewDisclosableFact("12-18发送方表示动工时把3个指标和标签基数建议发给Bob参考", visiblewrite.EpistemicObserved, "thread"),                   // i18n-ignore: synthetic IM regression fixture
		}),
		WithRequestedAction("询问Bob这周是否排得上该同步延迟指标埋点，动工时告知以便同步3个指标与标签基数建议"), // i18n-ignore: synthetic IM regression fixture
	)
	env := newTestIMEnvelope("act-p0-im-1", callerDraft)

	// Case 1: Natural IM compression dropping 12-18 / 12-25 / relay_ci MUST adopt with 0 guard codes.
	compressOut := "本周能排上区域A同步到区域B那 3 个延迟指标埋点吗？动工时叫我，我把指标和标签基数建议同步你。" // i18n-ignore: synthetic IM regression fixture
	resCompress := CoreCompose(context.Background(), &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"`+compressOut+`","pre_send_warnings":[]}`, false, "im-v1", 90, 32), nil
	}}, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !resCompress.Adopted() || resCompress.Degraded() || len(resCompress.GuardCodes()) != 0 || resCompress.Text() != compressOut {
		t.Fatalf("Case 1 (IM compression) failed: adopted=%v degraded=%v reject=%q guards=%v text=%q",
			resCompress.Adopted(), resCompress.Degraded(), resCompress.RejectCode(), resCompress.GuardCodes(), resCompress.Text())
	}

	// Case 2: Natural IM compression localizing 12-18 -> 12月18日 MUST adopt with 0 guard codes.
	localizeOut := "12月18日约的区域A同步到区域B那 3 个指标埋点这周能排上吗？动工时同步我一下，我把指标和标签建议发你。" // i18n-ignore: synthetic IM regression fixture
	resLocalize := CoreCompose(context.Background(), &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"`+localizeOut+`","pre_send_warnings":[]}`, false, "im-v1", 90, 34), nil
	}}, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !resLocalize.Adopted() || resLocalize.Degraded() || len(resLocalize.GuardCodes()) != 0 || resLocalize.Text() != localizeOut {
		t.Fatalf("Case 2 (localized date) failed: adopted=%v degraded=%v reject=%q guards=%v text=%q",
			resLocalize.Adopted(), resLocalize.Degraded(), resLocalize.RejectCode(), resLocalize.GuardCodes(), resLocalize.Text())
	}

	// Case 3 & 5: Hard anti-fabrication redlines & faults MUST fail closed, preserve caller's
	// first-person draft, AND surface deterministic missing_required_reference warnings when an
	// authorized intent ref URL is absent from the preserved caller draft.
	const specURL = "https://docs.example.com/spec/1"
	verIntent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("12-18约定relay_ci v1.0.35 同步3个指标 ("+specURL+")", visiblewrite.EpistemicObserved, "thread"), // i18n-ignore: synthetic fixture
		}),
		WithRequestedAction("确认这周能否排期"), // i18n-ignore: synthetic fixture
		WithIntentRefs([]IntentRef{NewIntentRef("SPEC-1", "Sync Spec", specURL, "")}),
	)
	mention := visiblewrite.NewMentionRef("ou_bob", "Bob", "")
	draftWithMentionNoURL := "@Bob " + callerDraft
	envStrictNoURL := newTestIMEnvelope("act-p0-strict", draftWithMentionNoURL, mention)
	badCandidates := []struct {
		name      string
		comp      Completer
		wantGuard string
	}{
		{
			name: "fabricated_url",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob 看下 https://evil.example.com/fake 和 `+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagUnauthorizedFreeTextURL.String(),
		},
		{
			name: "mutated_identifier",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob 本周能排上 other_ci 那 3 个指标吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagASCIISymbolMutated.String(),
		},
		{
			name: "mutated_semver",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob 本周能排上 v1.0.36 那 3 个指标吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagASCIISymbolMutated.String(),
		},
		{
			name: "fabricated_wrong_date",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob 12月19日约的那 3 个指标这周能排上吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagASCIISymbolMutated.String(),
		},
		{
			name: "date_digit_leaked_into_count",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob 本周能排上那 18 个指标吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagASCIISymbolMutated.String(),
		},
		{
			name: "unauthorized_mention",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob @Mallory 本周能排上那 3 个指标吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagUnauthorizedFreeTextMention.String(),
		},
		{
			name: "raw_at_tag",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"<at user_id=\"ou_bob\">Bob</at> 这周能排上吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagRawNativeTag.String(),
		},
		{
			name: "dropped_authorized_url_slot",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob 这周能排上那 3 个指标吗？"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagUnresolvedReference.String(),
		},
		{
			name: "dropped_authorized_mention_slot",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"这周能排上那 3 个指标吗？`+specURL+`"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			}},
			wantGuard: visiblewrite.DiagUnresolvedReference.String(),
		},
		{
			name: "provider_error",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return CompletionResponse{}, errors.New("upstream 503")
			}},
		},
		{
			name: "timeout",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return CompletionResponse{}, context.DeadlineExceeded
			}},
		},
		{
			name: "truncated",
			comp: &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"@Bob partial"}`, true, "m", 40, 10), nil
			}},
		},
		{
			name: "nil_completer",
			comp: nil,
		},
	}
	for _, tc := range badCandidates {
		t.Run("reject_and_preserve_"+tc.name, func(t *testing.T) {
			res := CoreCompose(context.Background(), tc.comp, verIntent, envStrictNoURL, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
			if res.Adopted() || !res.Degraded() {
				t.Fatalf("%s must fail closed and degrade: adopted=%v degraded=%v", tc.name, res.Adopted(), res.Degraded())
			}
			if tc.wantGuard != "" && !slices.Contains(res.GuardCodes(), tc.wantGuard) {
				t.Fatalf("%s guard codes = %v, want %q", tc.name, res.GuardCodes(), tc.wantGuard)
			}
			if res.Text() != draftWithMentionNoURL {
				t.Fatalf("%s degraded text overwrote caller draft: got %q, want %q", tc.name, res.Text(), draftWithMentionNoURL)
			}
			if strings.Contains(res.Text(), "12-18双方约定") || strings.Contains(res.Text(), "询问Bob这周是否排得上") { // i18n-ignore: synthetic regression check
				t.Fatalf("%s leaked third-person intent dump: %q", tc.name, res.Text())
			}
			// Asymmetric check: specURL is in intent.Refs() but absent from caller draft ->
			// deterministic safe-label notice token emitted (NO raw https:// URL, NO snake_case code).
			fws := res.FallbackWarnings()
			if len(fws) != 1 {
				t.Fatalf("%s expected 1 fallback warning, got %#v", tc.name, fws)
			}
			label, ok := visiblewrite.DecodeMissingRefNotice(fws[0])
			if !ok || label != "Sync Spec" || strings.Contains(fws[0], "https://") || strings.Contains(fws[0], "missing_required_reference") {
				t.Fatalf("%s invalid safe missing-ref notice: %#v (label=%q ok=%v)", tc.name, fws, label, ok)
			}
		})
	}

	// Titleless/ID-less ref URL falls back to sanitized host/…/tail via safeLinkLabel (no https://, no query).
	urlOnlyRefIntent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithIntentRefs([]IntentRef{NewIntentRef("", "", "https://docs.example.com/team/spec/42?token=secret", "")}),
	)
	urlOnlyWarns := MissingRequiredRefWarnings(draftWithMentionNoURL, urlOnlyRefIntent)
	if len(urlOnlyWarns) != 1 {
		t.Fatalf("expected 1 safe-label warning for titleless ref, got %#v", urlOnlyWarns)
	}
	if lbl, ok := visiblewrite.DecodeMissingRefNotice(urlOnlyWarns[0]); !ok || lbl != "docs.example.com/…/42" ||
		strings.Contains(urlOnlyWarns[0], "https://") || strings.Contains(urlOnlyWarns[0], "token=secret") {
		t.Fatalf("titleless ref notice leaked URL/query: %#v (label=%q ok=%v)", urlOnlyWarns, lbl, ok)
	}
	// Invisible-char disguised URL in r.Title() MUST be normalized before URL check and fall back to safeLinkLabel.
	disguisedTitleIntent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithIntentRefs([]IntentRef{NewIntentRef("", "ht\u200btps://evil.example.com/phish", "https://docs.example.com/team/spec/42?token=secret", "")}),
	)
	disguisedWarns := MissingRequiredRefWarnings(draftWithMentionNoURL, disguisedTitleIntent)
	if len(disguisedWarns) != 1 {
		t.Fatalf("expected 1 safe-label warning for disguised URL title, got %#v", disguisedWarns)
	}
	if lbl, ok := visiblewrite.DecodeMissingRefNotice(disguisedWarns[0]); !ok || lbl != "docs.example.com/…/42" || strings.Contains(disguisedWarns[0], "evil.example.com") {
		t.Fatalf("disguised URL title was not sanitized to safeLinkLabel: %#v (label=%q ok=%v)", disguisedWarns, lbl, ok)
	}
	// Legitimate title containing a blocked scheme substring (e.g., "JavaScript: The Good Parts")
	// MUST fall back through ID -> safeLinkLabel -> "authorized_link" rather than silently dropping the warning.
	for _, tc := range []struct {
		name      string
		id, title string
		rawURL    string
		wantLabel string
	}{
		{"title_scheme_falls_back_to_id", "BOOK-42", "JavaScript: The Good Parts", "https://docs.example.com/team/books/42", "BOOK-42"},
		{"title_and_id_scheme_fall_back_to_url_label", "data:text/plain,x", "JavaScript: The Good Parts", "https://docs.example.com/team/books/42", "docs.example.com/…/42"},
		{"url_tail_scheme_falls_back_to_authorized_link", "", "JavaScript: The Good Parts", "https://docs.example.com/javascript:foo", "authorized_link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fbIntent := NewOutboundIntent(
				rec, visiblewrite.PurposeAsk,
				WithIntentRefs([]IntentRef{NewIntentRef(tc.id, tc.title, tc.rawURL, "")}),
			)
			gotWarns := MissingRequiredRefWarnings(draftWithMentionNoURL, fbIntent)
			if len(gotWarns) != 1 {
				t.Fatalf("%s dropped missing-ref warning: got %#v", tc.name, gotWarns)
			}
			if lbl, ok := visiblewrite.DecodeMissingRefNotice(gotWarns[0]); !ok || lbl != tc.wantLabel {
				t.Fatalf("%s decoded (%q, %v), want (%q, true); raw=%q", tc.name, lbl, ok, tc.wantLabel, gotWarns[0])
			}
		})
	}
	// Untrusted LLM pre_send_warnings attempting to spoof __missing_ref__: (raw URL, invisible-char nested,
	// or empty marker) MUST NEVER survive with missing_ref prefix or trigger DecodeMissingRefNotice.
	spoofModel := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		b, _ := json.Marshal(map[string]any{
			"text": "本周能排上区域A同步到区域B那 3 个延迟指标埋点吗？", // i18n-ignore: synthetic IM compression fixture
			"pre_send_warnings": []string{
				"__missing_ref__:https://evil.example.com/phish",
				"\u200b__missing_ref__:__missing_ref__:Spoof",
				"__missing_ref__:",
			},
		})
		return NewCompletionResponse(string(b), false, "spoof-m", 40, 20), nil
	}}
	spoofRes := CoreCompose(context.Background(), spoofModel, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if !spoofRes.Adopted() {
		t.Fatalf("expected valid compressed candidate to adopt: reject=%q guards=%v", spoofRes.RejectCode(), spoofRes.GuardCodes())
	}
	if len(spoofRes.PreSendWarnings()) != 2 {
		t.Fatalf("empty __missing_ref__: warning must be dropped, got %#v", spoofRes.PreSendWarnings())
	}
	for _, w := range spoofRes.PreSendWarnings() {
		if lbl, ok := visiblewrite.DecodeMissingRefNotice(w); ok || strings.Contains(w, "__missing_ref__:") {
			t.Fatalf("LLM spoofed missing_ref warning survived parseCoreModelOutput: %q (decoded=%q ok=%v)", w, lbl, ok)
		}
	}

	// Symmetric check: when specURL IS already present in caller draft, FallbackWarnings is empty.
	draftWithURL := "@Bob " + callerDraft + " " + specURL
	envStrictWithURL := newTestIMEnvelope("act-p0-strict-url", draftWithURL, mention)
	resWithURL := CoreCompose(context.Background(), nil, verIntent, envStrictWithURL, ContextPack{}, DefaultIMDeadline, nil)
	if resWithURL.Text() != draftWithURL || len(resWithURL.FallbackWarnings()) != 0 {
		t.Fatalf("draft already containing specURL must emit 0 FallbackWarnings: text=%q warnings=%#v", resWithURL.Text(), resWithURL.FallbackWarnings())
	}

	// Case 4: Pure-intent (empty draft) AND sanitized-empty (<at>-only draft stripped by PrepareEnvelope)
	// BOTH degrade cleanly to plain disclosable_facts + requested_action without blank body.
	for _, tc := range []struct {
		name  string
		draft string
	}{
		{"empty_pure_intent", ""},
		{"sanitized_empty_raw_at", `<at user_id="ou_evil">Evil</at>`},
	} {
		t.Run("pure_fallback_"+tc.name, func(t *testing.T) {
			pureRes := CoreCompose(context.Background(), nil, intent, newTestIMEnvelope("act-p0-"+tc.name, tc.draft), ContextPack{}, DefaultIMDeadline, nil)
			if pureRes.Adopted() || !pureRes.Degraded() || !strings.Contains(pureRes.Text(), "12-18") || !strings.Contains(pureRes.Text(), "询问Bob这周是否排得上") { // i18n-ignore: synthetic fixture
				t.Fatalf("%s degraded mismatch: adopted=%v text=%q", tc.name, pureRes.Adopted(), pureRes.Text())
			}
			if len(pureRes.FallbackWarnings()) != 0 {
				t.Fatalf("%s pure-intent fallback should not emit missing_required_reference: %#v", tc.name, pureRes.FallbackWarnings())
			}
		})
	}

	// Case 6: Unexposed symbol present ONLY in origDraft (absent from intent/pack) MUST be REJECTED by Airlock!
	unexposedDraftEnv := newTestIMEnvelope("act-p0-unexposed", "Internal scratch note mentioning secret_flag_x9")
	unexposedIntent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Sender wants a quick check on the relay metric before Friday.", visiblewrite.EpistemicObserved, "thread"),
		}),
		WithRequestedAction("Ask Bob to confirm if he can review it this week."),
	)
	unexposedRes := CoreCompose(context.Background(), &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"Could you check secret_flag_x9 before Friday?"}`, false, "m", 40, 15), nil
	}}, unexposedIntent, unexposedDraftEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
	if unexposedRes.Adopted() || !unexposedRes.SafetyRejected() || !slices.Contains(unexposedRes.GuardCodes(), visiblewrite.DiagASCIISymbolMutated.String()) {
		t.Fatalf("symbol present ONLY in unexposed origDraft must be rejected as mutated: adopted=%v safety=%v guards=%v",
			unexposedRes.Adopted(), unexposedRes.SafetyRejected(), unexposedRes.GuardCodes())
	}

	// Case 7: Positive channel matrix — IM allows compression/localization & caller-draft fallback;
	// Email, WebPublish, and Doc keep strict RegisterEngineer retention & structured intent fallback!
	matrixFacts := []DisclosableFact{
		NewDisclosableFact("12-18 sync confirmed for relay_ci with 3 metrics.", visiblewrite.EpistemicObserved, "thread"),
	}
	matrixAsk := "Confirm if this week works."
	for _, ch := range []visiblewrite.Channel{
		visiblewrite.ChannelIM,
		visiblewrite.ChannelEmail,
		visiblewrite.ChannelWebPublish,
		visiblewrite.ChannelDoc,
	} {
		t.Run("channel_"+ch.String(), func(t *testing.T) {
			aud := AudienceIMDM
			if ch == visiblewrite.ChannelDoc {
				aud = AudienceDoc
			}
			chIntent := NewOutboundIntent(
				NewRecipientProfile(aud, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer"),
				visiblewrite.PurposeAsk,
				WithDisclosableFacts(matrixFacts),
				WithRequestedAction(matrixAsk),
			)
			pol := visiblewrite.NewToolPolicy("channel_test", visiblewrite.AudienceHumanExternal, visiblewrite.WithFormat(visiblewrite.FormatPlain))
			chEnv := visiblewrite.NewEnvelope(
				pol, "Caller local draft note.",
				visiblewrite.WithActionID("act-ch-"+ch.String()),
				visiblewrite.WithChannel(ch),
				visiblewrite.WithOrigin(visiblewrite.OriginMain),
				visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
				visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(ch, "dest-1")),
			)
			comp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(`{"text":"12\u670818\u65e5 confirmed for 3 metrics. Confirm if this week works."}`, false, "m", 40, 20), nil
			}}
			res := CoreCompose(context.Background(), comp, chIntent, chEnv, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
			wantIM := ch == visiblewrite.ChannelIM
			if res.Adopted() != wantIM {
				t.Fatalf("channel=%s adopted=%v, want %v (guards=%v)", ch, res.Adopted(), wantIM, res.GuardCodes())
			}
			// Degraded fallback (nil completer): IM preserves caller draft; non-IM keeps structured intentBody!
			deg := CoreCompose(context.Background(), nil, chIntent, chEnv, ContextPack{}, DefaultIMDeadline, nil)
			if wantIM {
				if deg.Text() != "Caller local draft note." {
					t.Fatalf("channel=im degraded text = %q, want caller draft", deg.Text())
				}
			} else {
				if !strings.Contains(deg.Text(), "relay_ci") || strings.Contains(deg.Text(), "Caller local draft note.") {
					t.Fatalf("channel=%s degraded text must keep structured intentBody, got %q", ch, deg.Text())
				}
			}
		})
	}
}

func TestCoreComposeIMDegradedFallbackAndAirlockRapid(t *testing.T) {
	draftShapes := []string{"non_empty_first_person", "empty_pure_intent"}
	fallbackModes := []string{
		"guard_mutated_symbol",
		"guard_fabricated_url",
		"guard_wrong_date",
		"guard_raw_at",
		"guard_dropped_url_slot",
		"timeout",
		"provider_error",
		"truncated",
		"empty_output",
		"nil_completer",
	}
	imSuccessModes := []string{"compress_omit_symbols", "localize_date"}
	servicePool := []string{"relay_ci", "ingest_gw", "sync_worker"}
	badServicePool := []string{"relay_prod", "ingest_v2", "sync_other"}
	datePool := [][3]string{
		{"12-18", "12\u670818\u65e5", "12\u670819\u65e5"},
		{"03-05", "3\u67085\u65e5", "3\u67086\u65e5"},
		{"2026-12-18", "2026\u5e7412\u670818\u65e5", "2026\u5e7412\u670819\u65e5"},
	}

	modeHits := make(map[string]int, len(fallbackModes))
	successHits := make(map[string]int, len(imSuccessModes))
	var draftPreservedHits, pureIntentDegradedHits int

	rapid.Check(t, func(rt *rapid.T) {
		svc := rapid.SampledFrom(servicePool).Draw(rt, "svc")
		badSvc := rapid.SampledFrom(badServicePool).Draw(rt, "badSvc")
		dt := rapid.SampledFrom(datePool).Draw(rt, "date")

		const authURL = "https://docs.example.com/spec/9"
		callerDraft := "Can we schedule those 3 metrics this week? (" + authURL + ")"
		thirdPersonMarker := "THIRD_PERSON_FACT_MARKER_" + svc
		rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer")
		intent := NewOutboundIntent(
			rec, visiblewrite.PurposeAsk,
			WithDisclosableFacts([]DisclosableFact{
				NewDisclosableFact(thirdPersonMarker+" agreed on "+dt[0]+" for "+svc+" 3 metrics ("+authURL+")", visiblewrite.EpistemicObserved, "thread"),
			}),
			WithRequestedAction("Ask Bob to confirm schedule for 3 metrics."),
			WithIntentRefs([]IntentRef{NewIntentRef("SPEC-9", "Spec", authURL, "")}),
		)

		// Deterministically iterate BOTH finite draft shapes so rapid coverage never flakes.
		for _, shape := range draftShapes {
			draft := ""
			if shape == "non_empty_first_person" {
				draft = callerDraft
			}
			env := newTestIMEnvelope("act-rapid-im-"+shape, draft)

			// 1. Deterministically verify BOTH valid IM compression modes for the drawn inputs.
			for _, okMode := range imSuccessModes {
				var okText string
				if okMode == "compress_omit_symbols" {
					okText = "Can we schedule those 3 metrics this week? " + authURL
				} else {
					okText = dt[1] + " agreed on 3 metrics — can we schedule this week? " + authURL
				}
				okRes := CoreCompose(context.Background(), &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
					b, _ := json.Marshal(map[string]any{"text": okText})
					return NewCompletionResponse(string(b), false, "im-ok", 40, 20), nil
				}}, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
				if !okRes.Adopted() || okRes.Degraded() {
					rt.Fatalf("IM success mode %s rejected: reject=%q guards=%v", okMode, okRes.RejectCode(), okRes.GuardCodes())
				}
				successHits[okMode]++
			}

			// 2. Deterministically iterate ALL 10 mandatory fallback modes for the drawn inputs so
			//    every fallback mode is always exercised with zero flake risk.
			for _, fbMode := range fallbackModes {
				var comp Completer
				switch fbMode {
				case "guard_mutated_symbol":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						b, _ := json.Marshal(map[string]any{"text": "Schedule " + badSvc + " 3 metrics? " + authURL})
						return NewCompletionResponse(string(b), false, "m", 40, 20), nil
					}}
				case "guard_fabricated_url":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						b, _ := json.Marshal(map[string]any{"text": "Schedule 3 metrics? " + authURL + " https://evil.example.com/x"})
						return NewCompletionResponse(string(b), false, "m", 40, 20), nil
					}}
				case "guard_wrong_date":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						b, _ := json.Marshal(map[string]any{"text": dt[2] + " schedule 3 metrics? " + authURL})
						return NewCompletionResponse(string(b), false, "m", 40, 20), nil
					}}
				case "guard_raw_at":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						b, _ := json.Marshal(map[string]any{"text": `<at user_id="ou_evil">Evil</at> schedule 3 metrics? ` + authURL})
						return NewCompletionResponse(string(b), false, "m", 40, 20), nil
					}}
				case "guard_dropped_url_slot":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						b, _ := json.Marshal(map[string]any{"text": "Schedule 3 metrics this week?"})
						return NewCompletionResponse(string(b), false, "m", 40, 20), nil
					}}
				case "timeout":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						return CompletionResponse{}, context.DeadlineExceeded
					}}
				case "provider_error":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						return CompletionResponse{}, errors.New("provider unavailable")
					}}
				case "truncated":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						return NewCompletionResponse(`{"text":"partial"}`, true, "m", 40, 10), nil
					}}
				case "empty_output":
					comp = &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
						return NewCompletionResponse(`{"text":""}`, false, "m", 40, 5), nil
					}}
				case "nil_completer":
					comp = nil
				}

				fbRes := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultIMDeadline, nil, testSurfacePrompts())
				if fbRes.Adopted() || !fbRes.Degraded() {
					rt.Fatalf("fallback mode %s unexpectedly adopted: %+v", fbMode, fbRes)
				}
				modeHits[fbMode]++
				if shape == "non_empty_first_person" {
					if fbRes.Text() != callerDraft || strings.Contains(fbRes.Text(), thirdPersonMarker) {
						rt.Fatalf("mode=%s overwrote caller draft with intent dump: got %q, want %q", fbMode, fbRes.Text(), callerDraft)
					}
					draftPreservedHits++
				} else {
					if !strings.Contains(fbRes.Text(), thirdPersonMarker) || !strings.Contains(fbRes.Text(), authURL) {
						rt.Fatalf("mode=%s pure-intent fallback missing facts/url: %q", fbMode, fbRes.Text())
					}
					pureIntentDegradedHits++
				}
			}
		}
	})

	for _, m := range fallbackModes {
		if modeHits[m] == 0 {
			t.Fatalf("rapid coverage gap: fallback mode %s hit 0 times", m)
		}
	}
	for _, m := range imSuccessModes {
		if successHits[m] == 0 {
			t.Fatalf("rapid coverage gap: success mode %s hit 0 times", m)
		}
	}
	if draftPreservedHits == 0 || pureIntentDegradedHits == 0 {
		t.Fatalf("rapid coverage gap: draftPreserved=%d pureIntent=%d", draftPreservedHits, pureIntentDegradedHits)
	}
}
