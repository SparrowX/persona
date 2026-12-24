package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestPreSendWarningsAdoptionUnchangedAndLeakClosure(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("lark:user")

	t.Run("adopted_rewrite_and_adopted_unchanged_surface_warnings_with_zero_friction", func(t *testing.T) {
		baseline := "Daily sync job 305108658 failed during the morning run. Could you check if we should rerun it?"
		rewritten := "Hi! Daily sync job 305108658 failed during the morning run (no link available). Could you check whether we should rerun it?"
		wantWarn := "No console URL available for job 305108658"

		for _, tc := range []struct {
			name         string
			modelText    string
			wantComposed bool
			wantApplied  bool
		}{
			{"adopted_rewrite", rewritten, true, true},
			{"adopted_unchanged_verbatim_baseline", baseline, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					return outboundcompose.NewCompletionResponse(
						`{"text":"`+tc.modelText+`","pre_send_warnings":["`+wantWarn+`"]}`,
						false, "core-direct-v1", 80, 25,
					), nil
				}}
				comp := New(host, WithCompleter(completer))
				actionID := comp.BeginMessageSendIngress()
				req := BuildMessageSendAsyncRequest(
					"m1", "s1", "outbound:"+tc.name, "ix_"+tc.name, "scope:"+tc.name,
					"larkcli", "ou_peer_human", "", "Peer Human",
					baseline, "Confirm rerun", visiblewrite.PurposeAsk,
					false, "", nil, "", false, string(defaultSender),
					visiblewrite.OriginMain, outboundcompose.ModeEnforce,
					WithAsyncEventID(actionID), WithAsyncIdentity("user"),
				)
				frozen := comp.ComposeSync(context.Background(), req)
				if frozen.Composed() != tc.wantComposed {
					t.Fatalf("Composed() = %v, want %v", frozen.Composed(), tc.wantComposed)
				}
				prepared, err := outboundtext.Prepare(baseline, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, prepCard, applied := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, nil, baseline, frozen.Composed(), frozen.DegradedExplicitIntent(), frozen.FinalText())
				if applied != tc.wantApplied {
					t.Fatalf("applied = %v, want %v", applied, tc.wantApplied)
				}
				effWarnings := frozen.EffectivePreSendWarnings(applied)
				if len(effWarnings) != 1 || effWarnings[0] != wantWarn {
					t.Fatalf("EffectivePreSendWarnings(%v) = %#v, want [%q]", applied, effWarnings, wantWarn)
				}
				rec, ok := comp.ActionLedger().Get(actionID)
				if !ok || len(rec.PreSendWarnings()) != 1 || rec.PreSendWarnings()[0] != wantWarn {
					t.Fatalf("ActionReceipt.PreSendWarnings = %#v (ok=%v), want [%q]", rec.PreSendWarnings(), ok, wantWarn)
				}
				wireRep, _, _, summary, _, _, _ := outboundvoice.BuildMessageSendCardArtifacts(
					i18n.En, proto.OutboundVoiceGateModeAdvisory,
					"larkcli", "ou_peer_human", "Peer Human", "", false, "",
					"", "user", defaultSender, prepOpts, protoOpts, prepCard,
					"", "ask", false, false, nil, applied, baseline, false, false,
					effWarnings...,
				)
				if !strings.Contains(summary, "Note before sending: "+wantWarn) {
					t.Fatalf("approval card summary missing pre-send warning notice:\n%s", summary)
				}
				if wireRep != nil && len(wireRep.HardBlocks) != 0 {
					t.Fatalf("pre-send warning must never create HardBlocks: %+v", wireRep.HardBlocks)
				}
			})
		}
	})

	t.Run("post_guard_rejected_rewrite_drops_warnings", func(t *testing.T) {
		mentions := []outboundtext.Mention{{UserID: "ou_peer_alice", Name: "Alice"}}
		baseline := "@Alice please confirm if we can start the rollout after staging."
		prepared, err := outboundtext.Prepare(baseline, mentions)
		if err != nil {
			t.Fatal(err)
		}
		// Model rewrites without preserving @Alice mention -> Core adopts (no mention refs attached to env here),
		// but ApplyFrozenOrDegradedMessageSendText rejects because @Alice was dropped from prepared mentions!
		completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse(
				`{"text":"Please confirm if we can start the rollout after staging.","pre_send_warnings":["POST_GUARD_DISCARDED_WARNING"]}`,
				false, "core-direct-v1", 70, 20,
			), nil
		}}
		comp := New(host, WithCompleter(completer))
		actionID := comp.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:postguard", "ix_pg", "scope:pg",
			"larkcli", "oc_team", "", "Team",
			prepared.EditableText, "Confirm rollout", visiblewrite.PurposeAsk,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID(actionID), WithAsyncIdentity("user"),
		)
		frozen := comp.ComposeSync(context.Background(), req)
		if !frozen.Composed() {
			t.Fatalf("expected composed candidate before post-guard check, got %+v", frozen)
		}
		_, prepCard, applied := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, mentions, baseline, frozen.Composed(), frozen.DegradedExplicitIntent(), frozen.FinalText())
		if applied {
			t.Fatal("post-compose mention guard must reject candidate that dropped @Alice")
		}
		if ws := frozen.EffectivePreSendWarnings(applied); len(ws) != 0 {
			t.Fatalf("post-guard-rejected candidate leaked pre-send warnings: %#v", ws)
		}
		_, _, _, summary, _, _, _ := outboundvoice.BuildMessageSendCardArtifacts(
			i18n.En, proto.OutboundVoiceGateModeAdvisory,
			"larkcli", "oc_team", "Team", "", false, "",
			"", "user", defaultSender, prepOpts, protoOpts, prepCard,
			"", "ask", false, false, nil, applied, baseline, false, false,
			frozen.EffectivePreSendWarnings(applied)...,
		)
		if strings.Contains(summary, "POST_GUARD_DISCARDED_WARNING") || strings.Contains(summary, "Note before sending:") {
			t.Fatalf("post-guard-rejected warning leaked onto card summary:\n%s", summary)
		}
	})

	t.Run("rejected_empty_timeout_breaker_and_shadow_candidates_never_leak_warnings", func(t *testing.T) {
		baseline := "Daily sync job 305108658 finished with warnings; please review before merge."
		cases := []struct {
			name string
			mode outboundcompose.Mode
			resp func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error)
		}{
			{
				name: "airlock_fabricated_url_reject",
				mode: outboundcompose.ModeEnforce,
				resp: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					return outboundcompose.NewCompletionResponse(
						`{"text":"See https://fabricated.example.com/job/305108658 for details.","pre_send_warnings":["REJECTED_URL_WARNING_DO_NOT_LEAK"]}`,
						false, "bad-m", 50, 20,
					), nil
				},
			},
			{
				name: "empty_text_json_with_warnings",
				mode: outboundcompose.ModeEnforce,
				resp: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					return outboundcompose.NewCompletionResponse(
						`{"text":"","pre_send_warnings":["EMPTY_TEXT_WARNING_DO_NOT_LEAK"]}`,
						false, "empty-m", 40, 10,
					), nil
				},
			},
			{
				name: "timeout_fallback",
				mode: outboundcompose.ModeEnforce,
				resp: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					return outboundcompose.CompletionResponse{}, context.DeadlineExceeded
				},
			},
			{
				name: "shadow_adopted_never_leaks_onto_card",
				mode: outboundcompose.ModeShadow,
				resp: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					return outboundcompose.NewCompletionResponse(
						`{"text":"Daily sync job 305108658 finished with warnings—could you review before merge?","pre_send_warnings":["SHADOW_CARD_WARNING_DO_NOT_LEAK"]}`,
						false, "shadow-m", 50, 20,
					), nil
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				comp := New(host, WithCompleter(&funcCompleter{fn: tc.resp}))
				actionID := comp.BeginMessageSendIngress()
				req := BuildMessageSendAsyncRequest(
					"m1", "s1", "outbound:"+tc.name, "ix_"+tc.name, "scope:"+tc.name,
					"larkcli", "ou_peer_human", "", "Peer Human",
					baseline, "Please review", visiblewrite.PurposeReview,
					false, "", nil, "", false, string(defaultSender),
					visiblewrite.OriginMain, tc.mode,
					WithAsyncEventID(actionID), WithAsyncIdentity("user"),
				)
				frozen := comp.ComposeSync(context.Background(), req)
				if ws := frozen.PreSendWarnings(); len(ws) != 0 {
					t.Fatalf("FrozenPublishResult.PreSendWarnings() leaked: %#v", ws)
				}
				if ws := frozen.EffectivePreSendWarnings(true); len(ws) != 0 {
					t.Fatalf("EffectivePreSendWarnings(true) leaked: %#v", ws)
				}
				if ws := frozen.EffectivePreSendWarnings(false); len(ws) != 0 {
					t.Fatalf("EffectivePreSendWarnings(false) leaked: %#v", ws)
				}
				if tc.mode == outboundcompose.ModeEnforce {
					if rec, ok := comp.ActionLedger().Get(actionID); ok && len(rec.PreSendWarnings()) != 0 {
						t.Fatalf("rejected enforce candidate leaked onto ActionReceipt.PreSendWarnings: %#v", rec.PreSendWarnings())
					}
				} else if tc.mode == outboundcompose.ModeShadow {
					if rec, ok := comp.ActionLedger().Get(actionID); !ok || len(rec.PreSendWarnings()) != 1 || rec.PreSendWarnings()[0] != "SHADOW_CARD_WARNING_DO_NOT_LEAK" {
						t.Fatalf("adopted shadow ActionReceipt should retain pre-send warning for shadow observability: ok=%v ws=%#v", ok, rec.PreSendWarnings())
					}
				}
			})
		}

		// Breaker-open fallback also yields 0 warnings.
		now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		ledger := outboundreceipt.NewActionLedger(
			outboundreceipt.WithLedgerClock(func() time.Time { return now }),
			outboundreceipt.WithBreakerThreshold(2),
		)
		for range 2 {
			id := ledger.BeginAction("", "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
			ledger.RecordModelCall(id, outboundreceipt.NewModelCallRecord(true, "m", 10, 5, 10, outboundreceipt.CallTimeout, "", outboundreceipt.AirlockDegradedPlain))
		}
		comp := New(host, WithActionLedger(ledger), WithClock(func() time.Time { return now }), WithCompleter(&funcCompleter{
			fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				t.Fatal("completer must not be called while breaker is OPEN")
				return outboundcompose.CompletionResponse{}, nil
			},
		}))
		openID := comp.BeginMessageSendIngress()
		reqOpen := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:open", "ix_open", "scope:open",
			"larkcli", "ou_peer_human", "", "Peer Human",
			baseline, "", visiblewrite.PurposeInform,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID(openID), WithAsyncIdentity("user"),
		)
		frozenOpen := comp.ComposeSync(context.Background(), reqOpen)
		if len(frozenOpen.PreSendWarnings()) != 0 || len(frozenOpen.EffectivePreSendWarnings(false)) != 0 {
			t.Fatalf("breaker-open fallback leaked warnings: %#v", frozenOpen.PreSendWarnings())
		}
	})
}

func TestIMAndInboxModeShadowRoutesThroughCoreComposeWithZeroLatency(t *testing.T) {
	dir := t.TempDir()
	host := newStubHost(t)
	host.telemetryDir = dir
	host.mode = outboundcompose.ModeShadow

	// Register a legacy IPC hook provider WITHOUT WithLegacyHookFallbackForTest to prove
	// production ModeShadow NEVER falls back to or double-invokes dead IPC hooks.
	legacyProv := &hookShadowProvider{id: "legacy-ipc-must-not-run", prepareRes: outboundhookwire.PrepareResult{Text: "unused"}}
	legacySrc := &hookShadowSource{}
	legacySrc.set(legacyProv)

	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("lark:user")

	// Gate completer on channels so we deterministically assert non-blocking return (ZERO sleep!).
	imStarted := make(chan outboundcompose.CompletionRequest, 1)
	imRelease := make(chan struct{})
	inboxStarted := make(chan outboundcompose.CompletionRequest, 1)
	inboxRelease := make(chan struct{})

	shadowIMText := "Hi! Staging passed all checks—please confirm if we can merge today."
	shadowInboxText := "Thanks for flagging this! We will verify the rollout window and follow up shortly."
	const secretDraftToken = "confidential staging draft marker"

	var callSeq atomic.Int32
	completer := &funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		n := callSeq.Add(1)
		if strings.Contains(req.UserPrompt(), "inbox-marker") {
			inboxStarted <- req
			<-inboxRelease
			return outboundcompose.NewCompletionResponse(
				`{"text":"`+shadowInboxText+`","pre_send_warnings":["Verify owner rollout slot"]}`,
				false, "core-shadow-inbox", 95, 28,
			), nil
		}
		if n == 1 {
			// RunAsyncDetached direct ModeShadow test.
			return outboundcompose.NewCompletionResponse(
				`{"text":"`+shadowIMText+`","pre_send_warnings":["Check config diff"]}`,
				false, "core-shadow-async", 85, 22,
			), nil
		}
		imStarted <- req
		<-imRelease
		return outboundcompose.NewCompletionResponse(
			`{"text":"`+shadowIMText+`","pre_send_warnings":["Confirm rollout owner"]}`,
			false, "core-shadow-im", 90, 24,
		), nil
	}}

	comp := New(host, WithCompleter(completer), WithHookProviders(legacySrc))

	// 1. Direct RunAsyncDetached in ModeShadow runs CoreCompose and publishes original baseline.
	asyncID := comp.BeginMessageSendIngress()
	asyncBaseline := "Staging passed all checks (" + secretDraftToken + "); please confirm if we can merge today."
	asyncReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:shadow-async", "ix_shadow_async", "scope:shadow-async",
		"larkcli", "ou_peer_human", "", "Peer Human",
		asyncBaseline, "Confirm merge", visiblewrite.PurposeAsk,
		false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeShadow,
		WithAsyncEventID(asyncID), WithAsyncIdentity("user"),
	)
	pubCh := make(chan FrozenPublishResult, 1)
	comp.RunAsyncDetached(asyncReq, func(_ context.Context, res FrozenPublishResult) {
		pubCh <- res
	})
	asyncFrozen := <-pubCh
	if asyncFrozen.Composed() || !asyncFrozen.UsedBaseline() || asyncFrozen.FinalText() != asyncFrozen.BaselineText() || len(asyncFrozen.PreSendWarnings()) != 0 {
		t.Fatalf("RunAsyncDetached ModeShadow must always publish clean baseline: %+v", asyncFrozen)
	}
	recAsync, ok := comp.ActionLedger().Get(asyncID)
	if !ok || !recAsync.ModelCalled() || recAsync.CoveredByPrimitive() || recAsync.BreakerAccounted() ||
		recAsync.AirlockOutcome() != outboundreceipt.AirlockPassed || len(recAsync.PreSendWarnings()) != 1 {
		t.Fatalf("RunAsyncDetached ModeShadow receipt mismatch: ok=%v rec=%+v", ok, recAsync)
	}

	// 2. ShadowMessageSendWithIntent returns IMMEDIATELY (non-blocking while completer is held!).
	imID := comp.BeginMessageSendIngress()
	imIntent := BuildMessageSendIntent(
		visiblewrite.PurposeAsk,
		"Confirm if we can merge today.",
		[]string{"Staging passed all checks " + secretDraftToken},
		nil, "", "engineering peer", false,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	ran := comp.ShadowMessageSendWithIntent(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "outbound:shadow-im", "ix_shadow_im",
		"larkcli", "ou_peer_human", "", "Peer Human",
		asyncBaseline, "Confirm merge", visiblewrite.PurposeAsk,
		false, "thread-ref-42", imIntent,
		"user", protoOpts, prepOpts, defaultSender, false,
		nil, "", false, visiblewrite.OriginLeader, imID, "Owner",
	)
	if !ran {
		t.Fatal("ShadowMessageSendWithIntent must return true for eligible ModeShadow draft")
	}
	var gotIMReq outboundcompose.CompletionRequest
	select {
	case gotIMReq = <-imStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async IM shadow CoreCompose invocation")
	}
	if !strings.Contains(gotIMReq.UserPrompt(), "Confirm if we can merge today.") {
		t.Fatalf("IM shadow CoreCompose prompt missing structured OutboundIntent: %s", gotIMReq.UserPrompt())
	}
	close(imRelease)

	// 3. ShadowInboxReplyWithHook returns IMMEDIATELY (non-blocking while completer is held!).
	inboxID := comp.BeginMessageSendIngress()
	inboxSnap := NewInboxShadowSnapshot(
		"item-shadow-1", "lark", "acct-1", "Release Thread", "incoming context",
		"m1", "s1", "", "oc_inbox_room", true, "", "", "", "", "",
		2, "inbox-marker: "+secretDraftToken+", we will verify the rollout window and follow up shortly.", "reply concisely",
	).WithEventID(inboxID).WithMentions([]connectorwire.InboxMention{{ID: "ou_bob", Name: "Bob"}})
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeShadow, inboxSnap)
	// ModeOff and ModeEnforce make zero additional calls.
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeOff, inboxSnap)
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeEnforce, inboxSnap)

	var gotInboxReq outboundcompose.CompletionRequest
	select {
	case gotInboxReq = <-inboxStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async Inbox shadow CoreCompose invocation")
	}
	if !strings.Contains(gotInboxReq.UserPrompt(), "inbox-marker") {
		t.Fatalf("Inbox shadow CoreCompose prompt missing draft content: %s", gotInboxReq.UserPrompt())
	}
	close(inboxRelease)

	// 4. Verbatim IM draft in ModeShadow skips CoreCompose cleanly with EligibilitySkippedVerbatim.
	verbID := comp.BeginMessageSendIngress()
	comp.ShadowMessageSendWithIntent(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "outbound:shadow-verb", "ix_shadow_verb",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"Send this exact line verbatim.", "", visiblewrite.PurposeInform,
		true, "", outboundcompose.OutboundIntent{},
		"user", protoOpts, prepOpts, defaultSender, false,
		nil, "", false, visiblewrite.OriginMain, verbID, "Owner",
	)

	comp.waitAsync()

	// Simulate baseline card render after shadow model call completes -> must NEVER trip breaker or mark adopted!
	comp.RecordRenderedCard(imID, asyncBaseline)

	if pn, _ := legacyProv.counts(); pn != 0 {
		t.Fatalf("production ModeShadow must NEVER invoke legacy IPC hook, calls=%d", pn)
	}
	if completer.calls.Load() != 3 {
		t.Fatalf("expected exactly 3 CoreCompose shadow calls (async + IM + Inbox), got %d", completer.calls.Load())
	}
	for _, tc := range []struct {
		name      string
		id        string
		wantModel string
	}{
		{"im_shadow", imID, "core-shadow-im"},
		{"inbox_shadow", inboxID, "core-shadow-inbox"},
	} {
		rec, ok := comp.ActionLedger().Get(tc.id)
		if !ok || !rec.ModelCalled() || rec.ModelName() != tc.wantModel || rec.CoveredByPrimitive() ||
			rec.BreakerAccounted() || rec.ComposedAdopted() || rec.AirlockOutcome() != outboundreceipt.AirlockPassed {
			t.Fatalf("%s receipt mismatch: ok=%v rec=%+v", tc.name, ok, rec)
		}
	}
	if recVerb, ok := comp.ActionLedger().Get(verbID); !ok || recVerb.ModelCalled() || recVerb.CoveredByPrimitive() || recVerb.EligibilityOutcome() != outboundreceipt.EligibilitySkippedVerbatim {
		t.Fatalf("verbatim shadow receipt mismatch: ok=%v rec=%+v", ok, recVerb)
	}

	// Verify anonymous funnel telemetry (mode=shadow) and ZERO raw prose in JSONL.
	rawJSONL, err := os.ReadFile(filepath.Join(dir, telemetryFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSONL), secretDraftToken) || strings.Contains(string(rawJSONL), shadowIMText) || strings.Contains(string(rawJSONL), shadowInboxText) {
		t.Fatalf("shadow funnel JSONL leaked raw prose:\n%s", string(rawJSONL))
	}
	recs := funnelRecords(readTelemetryRecords(t, dir))
	hasShadow := func(eventID, stage string) bool {
		return slices.ContainsFunc(recs, func(r map[string]any) bool {
			return r["event_id"] == eventID && r["checker"] == FunnelCheckerCompose && r["mode"] == FunnelModeShadow && r["stage"] == stage
		})
	}
	for _, eid := range []string{imID, inboxID} {
		for _, stage := range []string{FunnelStageEligible, FunnelStageInvoked, FunnelStageApplied} {
			if !hasShadow(eid, stage) {
				t.Fatalf("missing shadow funnel record event_id=%s stage=%s", eid, stage)
			}
		}
	}
}

func TestModeShadowNoModelProductionSkipsWithoutLegacyHookFallback(t *testing.T) {
	dir := t.TempDir()
	host := newStubHost(t)
	host.telemetryDir = dir
	legacyProv := &hookShadowProvider{id: "dead-ipc-hook", prepareRes: outboundhookwire.PrepareResult{Text: "unused"}}
	legacySrc := &hookShadowSource{}
	legacySrc.set(legacyProv)
	comp := New(host, WithHookProviders(legacySrc))
	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()

	imID := comp.BeginMessageSendIngress()
	comp.ShadowMessageSendWithHook(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "ix_nomodel", "larkcli", "ou_peer_human", "", "Peer Human",
		"Staging finished; please confirm rollout.", "Confirm rollout", "ask",
		"user", protoOpts, prepOpts, proto.SenderKey("lark:user"), false,
		nil, "", false, visiblewrite.OriginMain, imID, "Owner",
	)
	inboxID := comp.BeginMessageSendIngress()
	inboxSnap := NewInboxShadowSnapshot(
		"item-nomodel", "lark", "acct-1", "Team", "ctx",
		"m1", "s1", "", "oc_team", true, "", "", "", "", "",
		1, "Staging finished; please confirm rollout.", "reply",
	).WithEventID(inboxID)
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeShadow, inboxSnap)
	comp.waitAsync()

	if pn, _ := legacyProv.counts(); pn != 0 {
		t.Fatalf("production ModeShadow without model must NEVER fall back to legacy IPC hook, calls=%d", pn)
	}
	for _, id := range []string{imID, inboxID} {
		rec, ok := comp.ActionLedger().Get(id)
		if !ok || rec.CoveredByPrimitive() || rec.ModelCalled() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedNoModel {
			t.Fatalf("no-model shadow receipt mismatch for %s: ok=%v rec=%+v", id, ok, rec)
		}
	}
	recs := funnelRecords(readTelemetryRecords(t, dir))
	for _, id := range []string{imID, inboxID} {
		found := slices.ContainsFunc(recs, func(r map[string]any) bool {
			return r["event_id"] == id && r["checker"] == FunnelCheckerCompose &&
				r["mode"] == FunnelModeShadow && r["stage"] == FunnelStageSkipped && r["reason"] == FunnelReasonNoProvider
		})
		if !found {
			t.Fatalf("missing compose/skipped(no_provider, mode=shadow) for %s", id)
		}
	}
}

func TestModeShadowBreakerIsolationAirlockNoLeakAndHalfOpenProbeSafety(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	host := newStubHost(t)
	host.telemetryDir = dir
	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("lark:user")
	ledger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(func() time.Time { return now }),
		outboundreceipt.WithBreakerThreshold(5),
		outboundreceipt.WithBreakerWindow(15*time.Minute),
		outboundreceipt.WithBreakerCooldown(10*time.Minute),
	)

	var failMode atomic.Int32 // 0=airlock reject, 1=timeout, 2=provider error, 3=enforce OK
	probeEntered := make(chan struct{}, 1)
	probeRelease := make(chan struct{})
	var shadowBlocked atomic.Bool
	var completerCalls atomic.Int32
	const breakerBaseline = "Staging checks passed cleanly; please confirm if we can merge today."
	const breakerComposed = "Staging checks passed cleanly—could you confirm if we can merge today?"

	completer := &funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		completerCalls.Add(1)
		switch failMode.Load() {
		case 0:
			return outboundcompose.NewCompletionResponse(
				`{"text":"Check https://fabricated.example.com/nope before shipping.","pre_send_warnings":["DISCARDED_SHADOW_WARNING_DO_NOT_LEAK"]}`,
				false, "shadow-bad", 45, 18,
			), nil
		case 1:
			return outboundcompose.CompletionResponse{}, context.DeadlineExceeded
		case 2:
			return outboundcompose.CompletionResponse{}, errors.New("upstream unavailable")
		case 4:
			// Held half-open enforce probe.
			probeEntered <- struct{}{}
			<-probeRelease
			return outboundcompose.NewCompletionResponse(
				`{"text":"`+breakerComposed+`","pre_send_warnings":[]}`,
				false, "enforce-probe", 60, 20,
			), nil
		default:
			if shadowBlocked.Load() {
				t.Errorf("completer must not be called by shadow while breaker is non-closed")
			}
			return outboundcompose.NewCompletionResponse(
				`{"text":"`+breakerComposed+`","pre_send_warnings":[]}`,
				false, "enforce-ok", 60, 20,
			), nil
		}
	}}

	comp := New(host, WithCompleter(completer), WithActionLedger(ledger), WithClock(func() time.Time { return now }))

	// 1. 10 consecutive shadow failures (airlock reject with warning, timeout, error) + card render/abort
	//    NEVER trip the breaker, NEVER increment PaidZeroRenderCount, and NEVER leak warnings.
	for i := range 10 {
		failMode.Store(int32(i % 3))
		id := comp.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:shfail", "ix_shfail", "scope:shfail",
			"larkcli", "ou_peer_human", "", "Peer Human",
			breakerBaseline, "Confirm merge", visiblewrite.PurposeAsk,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, outboundcompose.ModeShadow,
			WithAsyncEventID(id), WithAsyncIdentity("user"),
		)
		frozen := comp.ComposeSync(context.Background(), req)
		if frozen.Composed() || !frozen.UsedBaseline() || len(frozen.PreSendWarnings()) != 0 {
			t.Fatalf("shadow failure %d corrupted baseline/warnings: %+v", i, frozen)
		}
		if i%2 == 0 {
			comp.RecordRenderedCard(id, frozen.BaselineText())
		} else {
			comp.RecordRenderAborted(id)
		}
		rec, ok := ledger.Get(id)
		if !ok || rec.CoveredByPrimitive() || rec.BreakerAccounted() || len(rec.PreSendWarnings()) != 0 {
			t.Fatalf("shadow failure %d leaked breaker/warnings onto receipt: ok=%v rec=%+v", i, ok, rec)
		}
		now = now.Add(5 * time.Second)
	}
	if snap := ledger.CoverageSnapshot(); snap.BreakerState() != outboundreceipt.BreakerClosed || snap.PaidZeroRenderCount() != 0 {
		t.Fatalf("10 shadow failures must not trip breaker or inflate PaidZeroRenderCount: %+v", snap)
	}

	// Subsequent ModeEnforce still executes immediately!
	failMode.Store(3)
	enfID := comp.BeginMessageSendIngress()
	enfReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:enf-after-shadow", "ix_enf_after", "scope:enf-after",
		"larkcli", "ou_peer_human", "", "Peer Human",
		breakerBaseline, "Confirm merge", visiblewrite.PurposeAsk,
		false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(enfID), WithAsyncIdentity("user"),
	)
	enfFrozen := comp.ComposeSync(context.Background(), enfReq)
	if !enfFrozen.Composed() {
		t.Fatalf("ModeEnforce after shadow failures should compose cleanly, got %+v", enfFrozen)
	}
	comp.RecordRenderedCard(enfID, enfFrozen.FinalText())

	// 2. Trip breaker OPEN via 5 real ModeEnforce timeouts.
	failMode.Store(1)
	for range 5 {
		id := comp.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:trip", "ix_trip", "scope:trip",
			"larkcli", "ou_peer_human", "", "Peer Human",
			breakerBaseline, "Confirm merge", visiblewrite.PurposeAsk,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID(id), WithAsyncIdentity("user"),
		)
		_ = comp.ComposeSync(context.Background(), req)
		now = now.Add(5 * time.Second)
	}
	if ledger.BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("expected BreakerOpen after 5 enforce timeouts, got %s", ledger.BreakerState())
	}

	// Advance past cooldown: shadow MUST still pre-gate read-only (0 LLM calls, MUST NOT flip Open -> HalfOpen!).
	now = now.Add(11 * time.Minute)
	callsBeforeOpenShadow := completerCalls.Load()
	shadowBlocked.Store(true)

	openIMID := comp.BeginMessageSendIngress()
	comp.ShadowMessageSendWithHook(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "ix_open_im", "larkcli", "ou_peer_human", "", "Peer Human",
		breakerBaseline, "Confirm merge", "ask",
		"user", protoOpts, prepOpts, defaultSender, false,
		nil, "", false, visiblewrite.OriginMain, openIMID, "Owner",
	)
	openInboxID := comp.BeginMessageSendIngress()
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeShadow, NewInboxShadowSnapshot(
		"item-open", "lark", "acct-1", "Team", "ctx",
		"m1", "s1", "", "oc_team", true, "", "", "", "", "",
		1, breakerBaseline, "reply",
	).WithEventID(openInboxID))
	comp.waitAsync()

	if completerCalls.Load() != callsBeforeOpenShadow {
		t.Fatalf("shadow invoked completer while breaker OPEN: before=%d after=%d", callsBeforeOpenShadow, completerCalls.Load())
	}
	if ledger.BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("shadow read-only check must not transition OPEN -> HalfOpen: got %s", ledger.BreakerState())
	}
	for _, id := range []string{openIMID, openInboxID} {
		rec, ok := ledger.Get(id)
		if !ok || rec.CoveredByPrimitive() || rec.ModelCalled() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBreakerOpen {
			t.Fatalf("breaker-open shadow receipt mismatch for %s: ok=%v rec=%+v", id, ok, rec)
		}
	}

	// 3. Start a real ModeEnforce HalfOpen probe (held in flight); concurrent shadow IM & Inbox calls
	//    must pre-gate with 0 LLM calls and NEVER wedge or consume the HalfOpen probe slot.
	shadowBlocked.Store(false)
	failMode.Store(4)
	probeID := comp.BeginMessageSendIngress()
	probeReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:probe", "ix_probe", "scope:probe",
		"larkcli", "ou_peer_human", "", "Peer Human",
		breakerBaseline, "Confirm merge", visiblewrite.PurposeAsk,
		false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(probeID), WithAsyncIdentity("user"),
	)
	probeDone := make(chan FrozenPublishResult, 1)
	go func() {
		probeDone <- comp.ComposeSync(context.Background(), probeReq)
	}()
	select {
	case <-probeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for enforce HalfOpen probe to enter completer")
	}
	if ledger.BreakerState() != outboundreceipt.BreakerHalfOpen {
		t.Fatalf("expected BreakerHalfOpen during enforce probe, got %s", ledger.BreakerState())
	}

	callsDuringProbe := completerCalls.Load()
	hoIMID := comp.BeginMessageSendIngress()
	hoSyncRes := comp.ComposeSync(context.Background(), BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:ho-sh", "ix_ho_sh", "scope:ho-sh",
		"larkcli", "ou_peer_human", "", "Peer Human",
		breakerBaseline, "Confirm merge", visiblewrite.PurposeAsk,
		false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeShadow,
		WithAsyncEventID(hoIMID), WithAsyncIdentity("user"),
	))
	if hoSyncRes.Composed() || !hoSyncRes.UsedBaseline() {
		t.Fatalf("HalfOpen shadow sync must return baseline: %+v", hoSyncRes)
	}
	hoInboxID := comp.BeginMessageSendIngress()
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeShadow, NewInboxShadowSnapshot(
		"item-ho", "lark", "acct-1", "Team", "ctx",
		"m1", "s1", "", "oc_team", true, "", "", "", "", "",
		1, breakerBaseline, "reply",
	).WithEventID(hoInboxID))
	comp.waitAsync()

	if completerCalls.Load() != callsDuringProbe {
		t.Fatalf("shadow called completer during HalfOpen probe: before=%d after=%d", callsDuringProbe, completerCalls.Load())
	}
	for _, id := range []string{hoIMID, hoInboxID} {
		rec, ok := ledger.Get(id)
		if !ok || rec.CoveredByPrimitive() || rec.ModelCalled() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBreakerOpen {
			t.Fatalf("HalfOpen shadow receipt mismatch for %s: ok=%v rec=%+v", id, ok, rec)
		}
	}

	// Release the real enforce probe and render its composed card -> breaker closes cleanly!
	close(probeRelease)
	probeFrozen := <-probeDone
	if !probeFrozen.Composed() {
		t.Fatalf("enforce HalfOpen probe failed to compose: %+v", probeFrozen)
	}
	comp.RecordRenderedCard(probeID, probeFrozen.FinalText())
	if ledger.BreakerState() != outboundreceipt.BreakerClosed {
		t.Fatalf("enforce HalfOpen probe should close breaker, got %s", ledger.BreakerState())
	}

	// Verify funnel logged compose/skipped(unavailable, mode=shadow) for breaker-open shadows.
	recs := funnelRecords(readTelemetryRecords(t, dir))
	for _, id := range []string{openIMID, openInboxID, hoIMID, hoInboxID} {
		found := slices.ContainsFunc(recs, func(r map[string]any) bool {
			return r["event_id"] == id && r["checker"] == FunnelCheckerCompose &&
				r["mode"] == FunnelModeShadow && r["stage"] == FunnelStageSkipped && r["reason"] == FunnelReasonUnavailable
		})
		if !found {
			t.Fatalf("missing compose/skipped(unavailable, mode=shadow) for %s", id)
		}
	}
}

func TestModeShadowIneligibleSkipsBeforeAsyncSemAndModelLookup(t *testing.T) {
	dir := t.TempDir()
	host := newStubHost(t)
	host.telemetryDir = dir
	// No completer wired (production nil model): verbatim and trivial-ack drafts must report
	// EligibilitySkippedVerbatim / EligibilitySkippedOther rather than EligibilitySkippedNoModel,
	// and must not block on or consume asyncSem even when asyncSem is completely full.
	comp := New(host)
	for range cap(comp.asyncSem) {
		comp.asyncSem <- struct{}{}
	}
	defer func() {
		for range cap(comp.asyncSem) {
			<-comp.asyncSem
		}
	}()

	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("lark:user")

	// 1. Verbatim IM draft in ModeShadow with no model & full asyncSem.
	verbID := comp.BeginMessageSendIngress()
	if ran := comp.ShadowMessageSendWithIntent(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "outbound:verb-nomodel", "ix_verb_nm",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"Send this exact text verbatim.", "", visiblewrite.PurposeInform,
		true, "", outboundcompose.OutboundIntent{},
		"user", protoOpts, prepOpts, defaultSender, false,
		nil, "", false, visiblewrite.OriginMain, verbID, "Owner",
	); ran {
		t.Fatal("verbatim IM shadow draft must return false without launching async work")
	}
	if rec, ok := comp.ActionLedger().Get(verbID); !ok || rec.CoveredByPrimitive() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedVerbatim {
		t.Fatalf("verbatim shadow without model misreported eligibility: ok=%v rec=%+v", ok, rec)
	}

	// 2. Trivial acknowledgement ("ok") IM & Inbox drafts in ModeShadow with no model & full asyncSem.
	ackIMID := comp.BeginMessageSendIngress()
	if ran := comp.ShadowMessageSendWithIntent(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "outbound:ack-nomodel", "ix_ack_nm",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"ok", "", visiblewrite.PurposeInform,
		false, "", outboundcompose.OutboundIntent{},
		"user", protoOpts, prepOpts, defaultSender, false,
		nil, "", false, visiblewrite.OriginMain, ackIMID, "Owner",
	); ran {
		t.Fatal("trivial-ack IM shadow draft must return false without launching async work")
	}
	if rec, ok := comp.ActionLedger().Get(ackIMID); !ok || rec.CoveredByPrimitive() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedOther {
		t.Fatalf("trivial-ack IM shadow without model misreported eligibility: ok=%v rec=%+v", ok, rec)
	}

	ackInboxID := comp.BeginMessageSendIngress()
	comp.ShadowInboxReplyWithHook(context.Background(), outboundcompose.ModeShadow, NewInboxShadowSnapshot(
		"item-ack", "lark", "acct-1", "Team", "ctx",
		"m1", "s1", "", "oc_team", true, "", "", "", "", "",
		1, "ok", "",
	).WithEventID(ackInboxID))
	if rec, ok := comp.ActionLedger().Get(ackInboxID); !ok || rec.CoveredByPrimitive() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedOther {
		t.Fatalf("trivial-ack Inbox shadow without model misreported eligibility: ok=%v rec=%+v", ok, rec)
	}

	// 3. Direct ComposeSync in ModeShadow with verbatim=true & no model also reports verbatim (not no_model).
	syncVerbID := comp.BeginMessageSendIngress()
	syncRes := comp.ComposeSync(context.Background(), BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:sync-verb", "ix_sv", "scope:sv",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"Send this exact text verbatim.", "", visiblewrite.PurposeInform,
		true, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeShadow,
		WithAsyncEventID(syncVerbID), WithAsyncIdentity("user"),
	))
	if syncRes.Composed() || !syncRes.UsedBaseline() {
		t.Fatalf("sync verbatim shadow must return baseline: %+v", syncRes)
	}
	if rec, ok := comp.ActionLedger().Get(syncVerbID); !ok || rec.CoveredByPrimitive() || rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedVerbatim {
		t.Fatalf("sync verbatim shadow without model misreported eligibility: ok=%v rec=%+v", ok, rec)
	}
}

func TestEffectivePreSendWarningsGateRapid(t *testing.T) {
	host := newStubHost(t)
	defaultSender := proto.SenderKey("lark:user")
	const (
		baseline  = "Daily sync job 305108658 finished with warnings; please confirm if we should rerun it."
		rewritten = "Daily sync job 305108658 finished with warnings (no link available)—please confirm if we should rerun it."
	)
	modes := []outboundcompose.Mode{outboundcompose.ModeOff, outboundcompose.ModeShadow, outboundcompose.ModeEnforce}
	outcomes := []string{"adopted_rewrite", "adopted_unchanged", "airlock_url_reject", "empty_text_json", "timeout"}
	warningPool := []string{
		"No console URL available for job 305108658",
		"Term X9-gate kept verbatim",
		"Based only on local records",
		"Confirm rollout owner before merge",
	}

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom(modes).Draw(rt, "mode")
		outcome := rapid.SampledFrom(outcomes).Draw(rt, "outcome")
		applied := rapid.Bool().Draw(rt, "applied")
		rawWarnings := rapid.SliceOfN(rapid.SampledFrom(warningPool), 0, 4).Draw(rt, "warnings")

		// Deduplicate expected warnings the same way CoreCompose does for adopted outputs.
		var expectedAdopted []string
		seen := make(map[string]struct{}, len(rawWarnings))
		for _, w := range rawWarnings {
			if _, dup := seen[w]; !dup {
				seen[w] = struct{}{}
				expectedAdopted = append(expectedAdopted, w)
			}
		}

		completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			switch outcome {
			case "adopted_rewrite":
				b, _ := json.Marshal(map[string]any{"text": rewritten, "pre_send_warnings": rawWarnings})
				return outboundcompose.NewCompletionResponse(string(b), false, "rapid-m", 40, 20), nil
			case "adopted_unchanged":
				b, _ := json.Marshal(map[string]any{"text": baseline, "pre_send_warnings": rawWarnings})
				return outboundcompose.NewCompletionResponse(string(b), false, "rapid-m", 40, 20), nil
			case "airlock_url_reject":
				b, _ := json.Marshal(map[string]any{"text": "See https://fabricated.example.com/305108658", "pre_send_warnings": rawWarnings})
				return outboundcompose.NewCompletionResponse(string(b), false, "rapid-m", 40, 20), nil
			case "empty_text_json":
				b, _ := json.Marshal(map[string]any{"text": "", "pre_send_warnings": rawWarnings})
				return outboundcompose.NewCompletionResponse(string(b), false, "rapid-m", 40, 20), nil
			default:
				return outboundcompose.CompletionResponse{}, context.DeadlineExceeded
			}
		}}

		comp := New(host, WithCompleter(completer))
		actionID := comp.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:rapid", "ix_rapid", "scope:rapid",
			"larkcli", "ou_peer_human", "", "Peer Human",
			baseline, "Confirm rerun", visiblewrite.PurposeAsk,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, mode,
			WithAsyncEventID(actionID), WithAsyncIdentity("user"),
		)
		frozen := comp.ComposeSync(context.Background(), req)

		isAdoptedOutcome := outcome == "adopted_rewrite" || outcome == "adopted_unchanged"
		wantSurface := mode == outboundcompose.ModeEnforce && isAdoptedOutcome && (!frozen.Composed() || applied)
		got := frozen.EffectivePreSendWarnings(applied)
		if !wantSurface {
			if len(got) != 0 {
				rt.Fatalf("mode=%s outcome=%s composed=%v applied=%v leaked warnings: %#v",
					mode, outcome, frozen.Composed(), applied, got)
			}
		} else {
			if !slices.Equal(got, expectedAdopted) {
				rt.Fatalf("mode=%s outcome=%s applied=%v got=%#v want=%#v",
					mode, outcome, applied, got, expectedAdopted)
			}
			// Defensive copy invariant: mutating returned slice must not affect subsequent calls.
			if len(got) > 0 {
				got[0] = "MUTATED_BY_CALLER"
				again := frozen.EffectivePreSendWarnings(applied)
				if !slices.Equal(again, expectedAdopted) {
					rt.Fatalf("EffectivePreSendWarnings did not return a defensive copy: %#v", again)
				}
			}
		}

		// Non-adopted candidates must NEVER leak warnings onto ActionReceipt in any mode.
		if !isAdoptedOutcome {
			if rec, ok := comp.ActionLedger().Get(actionID); ok && len(rec.PreSendWarnings()) != 0 {
				rt.Fatalf("non-adopted outcome=%s mode=%s leaked ActionReceipt.PreSendWarnings: %#v",
					outcome, mode, rec.PreSendWarnings())
			}
		}
	})
}

func TestEffectivePreSendWarningsGateRegression(t *testing.T) {
	// Saved regression covering the three boundary transitions of EffectivePreSendWarnings:
	// (a) ModeEnforce adopted-unchanged with applied=false preserves sender warnings;
	// (b) ModeEnforce adopted-rewrite with applied=false (post-guard rejection) drops warnings;
	// (c) ModeShadow adopted-rewrite with applied=true drops warnings on card while keeping receipt warnings.
	host := newStubHost(t)
	defaultSender := proto.SenderKey("lark:user")
	const (
		baseline  = "Daily sync job 305108658 finished with warnings; please confirm if we should rerun it."
		rewritten = "Daily sync job 305108658 finished with warnings (no link available)—please confirm if we should rerun it."
		warn      = "No console URL available for job 305108658"
	)

	run := func(mode outboundcompose.Mode, text string) (FrozenPublishResult, outboundreceipt.ActionReceipt) {
		b, _ := json.Marshal(map[string]any{"text": text, "pre_send_warnings": []string{warn}})
		comp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse(string(b), false, "reg-m", 40, 20), nil
		}}))
		id := comp.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:reg", "ix_reg", "scope:reg",
			"larkcli", "ou_peer_human", "", "Peer Human",
			baseline, "Confirm rerun", visiblewrite.PurposeAsk,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, mode,
			WithAsyncEventID(id), WithAsyncIdentity("user"),
		)
		res := comp.ComposeSync(context.Background(), req)
		rec, _ := comp.ActionLedger().Get(id)
		return res, rec
	}

	unchangedRes, _ := run(outboundcompose.ModeEnforce, baseline)
	if ws := unchangedRes.EffectivePreSendWarnings(false); len(ws) != 1 || ws[0] != warn {
		t.Fatalf("(a) adopted unchanged with applied=false = %#v, want [%q]", ws, warn)
	}
	rewriteRes, _ := run(outboundcompose.ModeEnforce, rewritten)
	if ws := rewriteRes.EffectivePreSendWarnings(false); len(ws) != 0 {
		t.Fatalf("(b) adopted rewrite with applied=false leaked %#v", ws)
	}
	shadowRes, shadowRec := run(outboundcompose.ModeShadow, rewritten)
	if ws := shadowRes.EffectivePreSendWarnings(true); len(ws) != 0 {
		t.Fatalf("(c) shadow adopted with applied=true leaked %#v", ws)
	}
	if ws := shadowRec.PreSendWarnings(); len(ws) != 1 || ws[0] != warn {
		t.Fatalf("(c) shadow ActionReceipt missing warning: %#v", ws)
	}
}
