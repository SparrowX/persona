package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestOutboundComposeAdaptVoiceCalibrationMessageSendInboxAndPrivacy(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	pureSamples := []string{
		"got it will check right now",
		"looks good let us ship it",
		"done on my side ping if needed",
		"merged just now",
	}

	type capturedCall struct {
		system string
		user   string
	}

	// 1. message_send enforce + shadow share IM catalog prompt AND voice_calibration wiring.
	t.Run("message_send_enforce_and_shadow", func(t *testing.T) {
		var sampleCalls atomic.Int32
		var mu sync.Mutex
		var got []capturedCall

		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		comp := New(
			sh,
			WithClock(func() time.Time { return now }),
			WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				mu.Lock()
				got = append(got, capturedCall{system: req.SystemPrompt(), user: req.UserPrompt()})
				mu.Unlock()
				return outboundcompose.NewCompletionResponse(`{"text":"Canary passed with 0 errors, ok to promote today?"}`, false, "im-m1", 80, 20), nil
			}}),
			WithOwnerStyleSamples(func(_ context.Context, channel, target, _ string, isGroup, allowBackfill bool, maxSamples int) ([]string, bool) {
				sampleCalls.Add(1)
				if channel != "larkcli" || target != "oc_peer_dm_1" || isGroup || !allowBackfill || maxSamples != voiceCalibrationSampleLimit {
					t.Errorf("unexpected ownerStyleSamples args: ch=%q target=%q grp=%v bf=%v max=%d", channel, target, isGroup, allowBackfill, maxSamples)
				}
				return pureSamples, true
			}),
		)

		intent := BuildMessageSendIntent(
			visiblewrite.PurposeAsk,
			"Can we promote to prod today?",
			[]string{"Canary passed with 0 errors."},
			nil, "", "", false,
			visiblewrite.RegisterEngineer,
			visiblewrite.PrivacyExternalShared,
		)
		// (a) Enforce sync
		reqEnf := BuildMessageSendAsyncRequest(
			"m1", "s1", "send-vc-enf", "card-1", "dedup-1",
			"larkcli", "oc_peer_dm_1", "acct-1", "Peer DM",
			"Canary passed with 0 errors. Can we promote to prod today?",
			"Can we promote to prod today?",
			visiblewrite.PurposeAsk, false, "", nil, "", false, "user",
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID("obe_11111111111111111111111111111111"),
			WithAsyncIntent(intent),
		)
		frozen := comp.ComposeSync(t.Context(), reqEnf)
		if !frozen.Composed() {
			t.Fatalf("message_send enforce did not adopt: %+v", frozen)
		}

		// (b) Shadow async
		prepOpts := []assistantwire.InboxOutboundOption{{Key: proto.SenderKey("user"), Identity: "user", Connector: "larkcli", ResolvedTarget: "oc_peer_dm_1"}}
		comp.ShadowMessageSendWithIntent(
			t.Context(), outboundcompose.ModeShadow,
			"m1", "s1", "send-vc-shd", "card-2",
			"larkcli", "oc_peer_dm_1", "acct-1", "Peer DM",
			"Canary passed with 0 errors. Can we promote to prod today?",
			"Can we promote to prod today?",
			visiblewrite.PurposeAsk, false, "", intent,
			"user", nil, prepOpts, proto.SenderKey("user"), false,
			nil, "", false, visiblewrite.OriginMain,
			"obe_22222222222222222222222222222222", "Owner",
		)
		comp.waitAsync()

		if sampleCalls.Load() != 2 {
			t.Fatalf("ownerStyleSamples calls = %d, want 2 (enforce + shadow)", sampleCalls.Load())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("completer calls = %d, want 2", len(got))
		}
		wantIMPrompt := prompts.RenderCoreComposeIM()
		for i, c := range got {
			if c.system != wantIMPrompt {
				t.Fatalf("call[%d] did not pass prompts.RenderCoreComposeIM()", i)
			}
			var payload struct {
				Recipient struct {
					VoiceCalibration *struct {
						Bucket      string   `json:"bucket"`
						SampleCount int      `json:"sample_count"`
						Punctuation string   `json:"punctuation"`
						Exemplars   []string `json:"exemplars"`
					} `json:"voice_calibration"`
				} `json:"recipient"`
			}
			if err := json.Unmarshal([]byte(c.user), &payload); err != nil {
				t.Fatalf("call[%d] unmarshal user prompt: %v", i, err)
			}
			if payload.Recipient.VoiceCalibration == nil ||
				payload.Recipient.VoiceCalibration.Bucket != "peer_dm" ||
				payload.Recipient.VoiceCalibration.SampleCount != 4 ||
				payload.Recipient.VoiceCalibration.Punctuation != "minimal" ||
				len(payload.Recipient.VoiceCalibration.Exemplars) != 3 {
				t.Fatalf("call[%d] unexpected voice_calibration: %+v", i, payload.Recipient.VoiceCalibration)
			}
		}
	})

	// 2. inbox_suggest enforce + shadow share IM catalog prompt AND voice_calibration wiring (group -> team_group).
	t.Run("inbox_suggest_enforce_and_shadow", func(t *testing.T) {
		var sampleCalls atomic.Int32
		var mu sync.Mutex
		var got []capturedCall

		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		comp := New(
			sh,
			WithClock(func() time.Time { return now }),
			WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				mu.Lock()
				got = append(got, capturedCall{system: req.SystemPrompt(), user: req.UserPrompt()})
				mu.Unlock()
				return outboundcompose.NewCompletionResponse(`{"text":"Checked the staging logs, looks ready for rollout."}`, false, "im-m2", 70, 18), nil
			}}),
			WithOwnerStyleSamples(func(_ context.Context, channel, target, _ string, isGroup, allowBackfill bool, _ int) ([]string, bool) {
				sampleCalls.Add(1)
				if channel != "lark" || target != "feed_team_grp" || !isGroup || !allowBackfill {
					t.Errorf("unexpected inbox ownerStyleSamples args: ch=%q target=%q grp=%v bf=%v", channel, target, isGroup, allowBackfill)
				}
				return pureSamples, true
			}),
		)

		snap := NewInboxShadowSnapshot(
			"item-vc-1", "lark", "acct-1", "Release Team", "Peer asked whether staging logs are clean.",
			"m1", "s1", "", "feed_team_grp", true, "", "", "", "", "", 1,
			"I checked the staging logs and it looks ready for rollout today.",
			"Confirm rollout readiness",
		)
		resEnf := comp.ComposeInboxReply(t.Context(), snap)
		if !resEnf.Composed() {
			t.Fatalf("inbox_suggest enforce did not adopt: %+v", resEnf)
		}
		comp.ShadowInboxReplyWithHook(t.Context(), outboundcompose.ModeShadow, snap.WithEventID("obe_33333333333333333333333333333333"))
		comp.waitAsync()

		if sampleCalls.Load() != 2 {
			t.Fatalf("inbox ownerStyleSamples calls = %d, want 2 (enforce + shadow)", sampleCalls.Load())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("inbox completer calls = %d, want 2", len(got))
		}
		for i, c := range got {
			if c.system != prompts.RenderCoreComposeIM() {
				t.Fatalf("inbox call[%d] did not use RenderCoreComposeIM()", i)
			}
			if !strings.Contains(c.user, `"bucket":"team_group"`) {
				t.Fatalf("inbox call[%d] missing team_group voice_calibration: %s", i, c.user)
			}
		}
	})

	// 3. PrivacyOwnerPrivate and invalid zero PrivacyScope{} strip any pre-attached calibration and skip callback (0 calls).
	t.Run("privacy_owner_private_and_invalid_scope_strip_and_skip_callback", func(t *testing.T) {
		preCal := outboundcompose.BuildVoiceCalibration(outboundcompose.VoiceBucketPeerDM, pureSamples)
		for _, tc := range []struct {
			name  string
			scope visiblewrite.PrivacyScope
		}{
			{name: "owner_private", scope: visiblewrite.PrivacyOwnerPrivate},
			{name: "invalid_zero_scope", scope: visiblewrite.PrivacyScope{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var sampleCalls atomic.Int32
				sh := newStubHost(t)
				sh.telemetryDir = t.TempDir()
				comp := New(
					sh,
					WithClock(func() time.Time { return now }),
					WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
						if strings.Contains(req.UserPrompt(), "voice_calibration") {
							t.Errorf("%s leaked voice_calibration: %s", tc.name, req.UserPrompt())
						}
						return outboundcompose.NewCompletionResponse(`{"text":"Private reminder saved."}`, false, "im-priv", 30, 10), nil
					}}),
					WithOwnerStyleSamples(func(context.Context, string, string, string, bool, bool, int) ([]string, bool) {
						sampleCalls.Add(1)
						return pureSamples, true
					}),
				)
				pol, _ := visiblewrite.LookupBuiltin("message_send")
				envPriv := visiblewrite.NewEnvelope(
					pol, "Private reminder saved.",
					visiblewrite.WithActionID("act-priv-1"),
					visiblewrite.WithChannel(visiblewrite.ChannelIM),
					visiblewrite.WithOrigin(visiblewrite.OriginMain),
					visiblewrite.WithPrivacyScope(tc.scope),
					visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelIM, "oc_priv")),
				)
				ctxReq := NewContextRequest("m1", "s1", "larkcli", "oc_priv", tc.scope, "Private reminder saved.")
				intentPriv := BuildMessageSendIntent(
					visiblewrite.PurposeInform, "", []string{"Private reminder saved."}, nil, "", "", false,
					visiblewrite.RegisterEngineer, tc.scope,
				).WithVoiceCalibration(preCal)
				req := NewAsyncPublishRequest("act-priv-1", envPriv, ctxReq, WithAsyncMode(outboundcompose.ModeEnforce), WithAsyncIntent(intentPriv))
				_ = comp.ComposeSync(t.Context(), req)
				if sampleCalls.Load() != 0 {
					t.Fatalf("%s must skip ownerStyleSamples callback completely, got %d calls", tc.name, sampleCalls.Load())
				}
			})
		}
	})

	// 4. Doc surface uses prompts.RenderCoreComposeDoc(), skips ownerStyleSamples (0 calls), and omits voice_calibration.
	t.Run("doc_surface_uses_doc_prompt_and_skips_voice_calibration", func(t *testing.T) {
		var sampleCalls atomic.Int32
		var gotSystem, gotUser string
		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}
		comp := New(
			host,
			WithClock(func() time.Time { return now }),
			WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				gotSystem, gotUser = req.SystemPrompt(), req.UserPrompt()
				return outboundcompose.NewCompletionResponse(`{"text":"## Outcome\n\nReliability reached 99.5%."}`, false, "doc-m1", 50, 20), nil
			}}),
			WithOwnerStyleSamples(func(context.Context, string, string, string, bool, bool, int) ([]string, bool) {
				sampleCalls.Add(1)
				return pureSamples, true
			}),
		)
		docIntent := outboundcompose.NewOutboundIntent(
			outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, visiblewrite.RegisterExecutive, visiblewrite.PrivacyExternalShared, ""),
			visiblewrite.PurposeInform,
			outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
				outboundcompose.NewDisclosableFact("Reliability reached 99.5%.", visiblewrite.EpistemicObserved, "metrics"),
			}),
		)
		res := comp.PrepareControlledDoc(t.Context(), NewDocBriefRequest(
			"m1", "s1", visiblewrite.PurposeInform, outboundcompose.DocOpNew, "",
			WithDocBriefDocTitle("Reliability Summary"),
			WithDocBriefIntent(docIntent),
			WithDocBriefAudienceRegister(visiblewrite.RegisterExecutive),
		))
		if !res.Composed() {
			t.Fatalf("doc compose failed: %+v", res)
		}
		if sampleCalls.Load() != 0 {
			t.Fatalf("doc surface must not invoke ownerStyleSamples callback, got %d calls", sampleCalls.Load())
		}
		if gotSystem != prompts.RenderCoreComposeDoc() {
			t.Fatal("doc surface did not pass prompts.RenderCoreComposeDoc()")
		}
		if strings.Contains(gotUser, "voice_calibration") {
			t.Fatalf("doc user prompt leaked voice_calibration: %s", gotUser)
		}
	})

	// 5. Cold-start (< 3 pure samples) omits voice_calibration cleanly from IM prompt.
	t.Run("cold_start_under_three_samples_omits_voice_calibration", func(t *testing.T) {
		var gotUser string
		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		comp := New(
			sh,
			WithClock(func() time.Time { return now }),
			WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				gotUser = req.UserPrompt()
				return outboundcompose.NewCompletionResponse(`{"text":"Staging check passed with zero issues."}`, false, "im-cold", 40, 12), nil
			}}),
			WithOwnerStyleSamples(func(context.Context, string, string, string, bool, bool, int) ([]string, bool) {
				return []string{"sample one", "sample two"}, true
			}),
		)
		intent := BuildMessageSendIntent(
			visiblewrite.PurposeInform, "", []string{"Staging check passed cleanly."}, nil, "", "", false,
			visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
		)
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "send-cold-1", "card-cold", "dedup-cold",
			"larkcli", "oc_cold_dm", "acct-1", "Cold Peer",
			"Staging check passed cleanly.", "",
			visiblewrite.PurposeInform, false, "", nil, "", false, "user",
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncIntent(intent),
		)
		if res := comp.ComposeSync(t.Context(), req); !res.Composed() {
			t.Fatalf("cold-start compose failed: %+v", res)
		}
		if strings.Contains(gotUser, "voice_calibration") {
			t.Fatalf("cold-start (< 3 samples) must omit voice_calibration: %s", gotUser)
		}
	})

	// 6. Cross-bucket & public backfill isolation: RegisterExecutive, RegisterExternal, and PrivacyPublic
	// MUST pass allowBackfill=false so cold-start exec/external/public never inherits peer_dm style.
	t.Run("exec_external_and_public_disable_cross_chat_backfill", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			reg   visiblewrite.AudienceRegister
			scope visiblewrite.PrivacyScope
		}{
			{name: "register_executive", reg: visiblewrite.RegisterExecutive, scope: visiblewrite.PrivacyExternalShared},
			{name: "register_external", reg: visiblewrite.RegisterExternal, scope: visiblewrite.PrivacyExternalShared},
			{name: "privacy_public", reg: visiblewrite.RegisterEngineer, scope: visiblewrite.PrivacyPublic},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var gotBackfill bool
				var gotCalls atomic.Int32
				var gotUser string
				sh := newStubHost(t)
				sh.telemetryDir = t.TempDir()
				comp := New(
					sh,
					WithClock(func() time.Time { return now }),
					WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
						gotUser = req.UserPrompt()
						return outboundcompose.NewCompletionResponse(`{"text":"Release status verified with zero regressions."}`, false, "im-bf", 40, 14), nil
					}}),
					WithOwnerStyleSamples(func(_ context.Context, _, _, _ string, _, allowBackfill bool, _ int) ([]string, bool) {
						gotCalls.Add(1)
						gotBackfill = allowBackfill
						if allowBackfill {
							return pureSamples, true
						}
						// Cold-start target has only 1 target-chat sample -> must omit voice_calibration.
						return []string{"single target sample"}, true
					}),
				)
				pol, _ := visiblewrite.LookupBuiltin("message_send")
				env := visiblewrite.NewEnvelope(
					pol, "Release status verified cleanly.",
					visiblewrite.WithActionID("act-bf-"+tc.name),
					visiblewrite.WithChannel(visiblewrite.ChannelIM),
					visiblewrite.WithOrigin(visiblewrite.OriginMain),
					visiblewrite.WithPrivacyScope(tc.scope),
					visiblewrite.WithAudienceRegister(tc.reg),
					visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelIM, "oc_bf_target")),
				)
				ctxReq := NewContextRequest("m1", "s1", "larkcli", "oc_bf_target", tc.scope, "Release status verified cleanly.")
				intent := BuildMessageSendIntent(
					visiblewrite.PurposeInform, "", []string{"Release status verified cleanly."}, nil, "", "", false,
					tc.reg, tc.scope,
				)
				req := NewAsyncPublishRequest("act-bf-"+tc.name, env, ctxReq, WithAsyncMode(outboundcompose.ModeEnforce), WithAsyncIntent(intent))
				if res := comp.ComposeSync(t.Context(), req); !res.Composed() {
					t.Fatalf("%s compose failed: %+v", tc.name, res)
				}
				if gotCalls.Load() != 1 {
					t.Fatalf("%s ownerStyleSamples calls = %d, want 1", tc.name, gotCalls.Load())
				}
				if gotBackfill {
					t.Fatalf("%s must pass allowBackfill=false", tc.name)
				}
				if strings.Contains(gotUser, "voice_calibration") {
					t.Fatalf("%s cold-start must omit voice_calibration when backfill is disabled: %s", tc.name, gotUser)
				}
			})
		}
	})
}
