package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type docToolTestHost struct {
	*docBriefStubHost
	todo           TodoContext
	hasTD          bool
	sessionPrivate func(machine, session, content string) bool
}

func (h *docToolTestHost) ActiveTodoContext(context.Context, string, string, string) (TodoContext, bool) {
	return h.todo, h.hasTD
}

func (h *docToolTestHost) DocPreparePrivate(_ context.Context, machine, session, content string) bool {
	if h.sessionPrivate != nil {
		return h.sessionPrivate(machine, session, content)
	}
	return false
}

func mustDecodeDocPrepareResp(t *testing.T, res proto.ToolResult) docPrepareToolResponse {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}
	if len(res.Content) == 0 {
		t.Fatal("empty tool result content")
	}
	var out docPrepareToolResponse
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("decode tool response %q: %v", res.Content[0].Text, err)
	}
	if !out.ActionID.Valid() || outboundvoice.NormalizeOutboundEventID(string(out.ActionID)) == "" {
		t.Fatalf("expected valid obe_<32hex> action_id, got %q", out.ActionID)
	}
	return out
}

func TestOutboundDocPrepareDomainNeutralAndModeOffHidden(t *testing.T) {
	sh := newStubHost(t)
	host := &docToolTestHost{docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeOff}}
	comp := New(host)

	// Redline #5: ModeOff hides outbound_doc_prepare completely and rejects calls.
	if tools := comp.DocPrepareTools(t.Context()); len(tools) != 0 {
		t.Fatalf("ModeOff DocPrepareTools = %v, want nil", tools)
	}
	if res := comp.CallDocPrepareTool(t.Context(), "m1", "s1", json.RawMessage(`{"raw_body":"hello"}`)); !res.IsError {
		t.Fatalf("ModeOff CallDocPrepareTool must refuse, got %+v", res)
	}
	if got := WireComposeMode(outboundcompose.ModeOff); got != "" {
		t.Fatalf("WireComposeMode(off) = %q, want empty", got)
	}
	if got := WireComposeMode(outboundcompose.ModeShadow); got != proto.OutboundComposeModeShadow {
		t.Fatalf("WireComposeMode(shadow) = %q, want shadow", got)
	}
	if got := WireComposeMode(outboundcompose.ModeEnforce); got != proto.OutboundComposeModeEnforce {
		t.Fatalf("WireComposeMode(enforce) = %q, want enforce", got)
	}

	// Shadow & Enforce expose strictly 1 domain-neutral tool sourced from internal/prompts/mcp.
	wantCatalog := prompts.Tool(DocPrepareToolName)
	for _, mode := range []outboundcompose.Mode{outboundcompose.ModeShadow, outboundcompose.ModeEnforce} {
		host.docBriefMode = mode
		tools := comp.DocPrepareTools(t.Context())
		if len(tools) != 1 || tools[0].Name != DocPrepareToolName {
			t.Fatalf("mode %s tools = %+v, want [%s]", mode, tools, DocPrepareToolName)
		}
		if tools[0].Description != wantCatalog.Description || string(tools[0].InputSchema) != string(wantCatalog.InputSchema) {
			t.Fatalf("mode %s tool drifted from prompts.Tool(%q)", mode, DocPrepareToolName)
		}
		if problems := toolschema.Problems(tools[0].InputSchema); len(problems) > 0 {
			t.Fatalf("mode %s schema rejected by Gemini validator: %v", mode, problems)
		}
		var schema struct {
			Properties struct {
				AudienceRegister struct {
					Enum []string `json:"enum"`
				} `json:"audience_register"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tools[0].InputSchema, &schema); err != nil {
			t.Fatalf("mode %s decode InputSchema: %v", mode, err)
		}
		allRegs := visiblewrite.AllAudienceRegisters()
		wantRegs := make([]string, len(allRegs))
		for i, r := range allRegs {
			wantRegs[i] = r.String()
		}
		if len(schema.Properties.AudienceRegister.Enum) != len(wantRegs) {
			t.Fatalf("mode %s audience_register.enum = %v, want exact 1-to-1 match with AllAudienceRegisters %v",
				mode, schema.Properties.AudienceRegister.Enum, wantRegs)
		}
		for i, want := range wantRegs {
			if schema.Properties.AudienceRegister.Enum[i] != want {
				t.Fatalf("mode %s audience_register.enum = %v, want %v",
					mode, schema.Properties.AudienceRegister.Enum, wantRegs)
			}
		}
		joined := strings.ToLower(tools[0].Name + "\n" + tools[0].Description + "\n" + string(tools[0].InputSchema))
		for _, forbidden := range []string{"feishu", "lark", "outbound-style", "proposal-brief"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("tool definition leaked vendor/extension token %q: %s", forbidden, joined)
			}
		}
	}
}

func TestOutboundDocPrepareAllDegradedBranchesIssueValidActionID(t *testing.T) {
	longDraft := "# Architecture Proposal\n\n## Context\n" +
		"Latency increased from 12ms to 48ms (target 10~20ms) across regional shards during peak load. " +
		"We propose partitioning queue consumers by shard key with bounded retry budgets.\n\n" +
		"## Current Status\n" +
		"Canary testing passed 72h soak verification with zero data loss and full idempotency.\n\n" +
		"## Decision Needed\n" +
		"- Approve 7-day dual-write rollout window or cut over directly?\n" +
		"- Reference: https://docs.example.com/specs/shard-retry\n"

	newEnv := func(mode outboundcompose.Mode, completer outboundcompose.Completer, restricted bool) (*Component, *outboundreceipt.ActionLedger) {
		now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		host := &docToolTestHost{
			docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: mode},
			hasTD:            restricted,
			todo:             NewTodoContext("td-priv", "Private Notes", "secret", "health", restricted),
		}
		ledger := outboundreceipt.NewActionLedger(
			outboundreceipt.WithLedgerClock(func() time.Time { return now }),
			outboundreceipt.WithBreakerThreshold(2),
			outboundreceipt.WithBreakerCooldown(5*time.Minute),
			outboundreceipt.WithBreakerProbeTTL(30*time.Second),
		)
		opts := []ComponentOption{
			WithClock(func() time.Time { return now }),
			WithActionLedger(ledger),
		}
		if completer != nil {
			opts = append(opts, WithCompleter(completer))
		}
		return New(host, opts...), ledger
	}

	okCompleter := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(
			`{"text":"## Decision Brief\n\n### Context\nLatency rose from 12ms to 48ms (10~20ms target). See https://docs.example.com/specs/shard-retry.\n\n### Decision Needed\nApprove 7-day dual-write rollout window.","pre_send_warnings":[]}`,
			false, "doc-model-v1", 90, 40,
		), nil
	}}

	// 1. ModeEnforce happy path (operation="create").
	compOK, _ := newEnv(outboundcompose.ModeEnforce, okCompleter, false)
	rawCreate, _ := json.Marshal(map[string]any{
		"title":             "Shard Retry Plan",
		"raw_body":          longDraft,
		"purpose":           "proposal_review",
		"operation":         "create",
		"audience_register": "executive",
		"doc_key":           "https://docs.example.com/docx/doxcnHappy1",
	})
	respOK := mustDecodeDocPrepareResp(t, compOK.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if !respOK.Applied || respOK.Status != "composed" || !strings.Contains(respOK.ProtocolNote, "PERSONA_OUTBOUND_ACTION_ID="+string(respOK.ActionID)) {
		t.Fatalf("happy enforce mismatch: %+v", respOK)
	}
	if strings.Contains(respOK.FinalDoc, "10~20ms") {
		t.Fatalf("expected tilde normalization in final_doc, got %q", respOK.FinalDoc)
	}

	// 2. verbatim=true -> valid action_id, untouched body, 0 LLM calls.
	var verbCalls atomic.Int32
	compVerb, _ := newEnv(outboundcompose.ModeEnforce, &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		verbCalls.Add(1)
		return outboundcompose.CompletionResponse{}, nil
	}}, false)
	rawVerb, _ := json.Marshal(map[string]any{
		"title":     "Literal Spec",
		"raw_body":  longDraft,
		"operation": "update",
		"verbatim":  true,
	})
	respVerb := mustDecodeDocPrepareResp(t, compVerb.CallDocPrepareTool(t.Context(), "m1", "s1", rawVerb))
	if respVerb.Applied || respVerb.FinalDoc != longDraft || respVerb.Status != "verbatim" || verbCalls.Load() != 0 {
		t.Fatalf("verbatim mismatch: calls=%d resp=%+v", verbCalls.Load(), respVerb)
	}

	// 3. PrivacyOwnerPrivate (restricted todo) -> valid action_id, untouched body, 0 LLM calls.
	var privCalls atomic.Int32
	compPriv, _ := newEnv(outboundcompose.ModeEnforce, &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		privCalls.Add(1)
		return outboundcompose.CompletionResponse{}, nil
	}}, true)
	rawPriv, _ := json.Marshal(map[string]any{"title": "Private", "raw_body": longDraft, "operation": "create"})
	respPriv := mustDecodeDocPrepareResp(t, compPriv.CallDocPrepareTool(t.Context(), "m1", "s1", rawPriv))
	if respPriv.Applied || respPriv.FinalDoc != longDraft || privCalls.Load() != 0 {
		t.Fatalf("owner_private mismatch: calls=%d resp=%+v", privCalls.Load(), respPriv)
	}

	// 4. Short / ineligible operations -> valid action_id, 0 LLM calls.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"short_body", map[string]any{"raw_body": "Short note.", "operation": "update"}},
		{"partial_edit", map[string]any{"raw_body": longDraft, "operation": "partial_edit"}},
		{"block_replace", map[string]any{"raw_body": longDraft, "operation": "block_replace"}},
		{"table", map[string]any{"raw_body": longDraft, "operation": "table"}},
		{"raw_dump", map[string]any{"raw_body": longDraft, "operation": "raw_dump"}},
	} {
		raw, _ := json.Marshal(tc.args)
		resp := mustDecodeDocPrepareResp(t, compVerb.CallDocPrepareTool(t.Context(), "m1", "s1", raw))
		if resp.Applied || resp.FinalDoc != tc.args["raw_body"].(string) {
			t.Fatalf("%s mismatch: %+v", tc.name, resp)
		}
	}

	// 5. ComposeModel == nil -> valid action_id (degraded).
	compNilModel, _ := newEnv(outboundcompose.ModeEnforce, nil, false)
	respNil := mustDecodeDocPrepareResp(t, compNilModel.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respNil.Applied || respNil.Status != "degraded" {
		t.Fatalf("nil model mismatch: %+v", respNil)
	}

	// 6. BreakerOpen -> valid action_id (degraded, 0 LLM calls).
	var breakerCalls atomic.Int32
	compOpen, ledgerOpen := newEnv(outboundcompose.ModeEnforce, &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		breakerCalls.Add(1)
		return outboundcompose.CompletionResponse{}, errors.New("upstream error")
	}}, false)
	// Trip threshold=2.
	for range 2 {
		id := ledgerOpen.BeginAction("", "doc", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
		ledgerOpen.RecordModelCall(id, outboundreceipt.NewModelCallRecord(true, "m", 10, 5, 10, outboundreceipt.CallError, "", outboundreceipt.AirlockNone))
	}
	if ledgerOpen.BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("expected BreakerOpen, got %s", ledgerOpen.BreakerState())
	}
	respOpen := mustDecodeDocPrepareResp(t, compOpen.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respOpen.Applied || respOpen.Status != "degraded" || breakerCalls.Load() != 0 {
		t.Fatalf("BreakerOpen mismatch: calls=%d resp=%+v", breakerCalls.Load(), respOpen)
	}

	// 7. BreakerHalfOpen (probe slot busy) -> valid action_id (degraded, 0 LLM calls).
	nowHO := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	shHO := newStubHost(t)
	hostHO := &docToolTestHost{docBriefStubHost: &docBriefStubHost{stubHost: shHO, docBriefMode: outboundcompose.ModeEnforce}}
	ledgerHO := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(func() time.Time { return nowHO }),
		outboundreceipt.WithBreakerThreshold(1),
		outboundreceipt.WithBreakerCooldown(time.Minute),
		outboundreceipt.WithBreakerProbeTTL(time.Minute),
	)
	tripID := ledgerHO.BeginAction("", "doc", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	ledgerHO.RecordModelCall(tripID, outboundreceipt.NewModelCallRecord(true, "m", 10, 5, 10, outboundreceipt.CallError, "", outboundreceipt.AirlockNone))
	nowHO = nowHO.Add(2 * time.Minute)
	probeID := ledgerHO.BeginAction("", "doc", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	if !ledgerHO.AllowPaidGeneration(probeID, nowHO) || ledgerHO.BreakerState() != outboundreceipt.BreakerHalfOpen {
		t.Fatalf("expected BreakerHalfOpen with probe in flight, got %s", ledgerHO.BreakerState())
	}
	compHO := New(hostHO, WithClock(func() time.Time { return nowHO }), WithActionLedger(ledgerHO), WithCompleter(okCompleter))
	respHO := mustDecodeDocPrepareResp(t, compHO.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respHO.Applied || respHO.Status != "degraded" {
		t.Fatalf("BreakerHalfOpen mismatch: %+v", respHO)
	}

	// 8. Model timeout -> valid action_id (degraded).
	compTimeout, _ := newEnv(outboundcompose.ModeEnforce, &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.CompletionResponse{}, context.DeadlineExceeded
	}}, false)
	respTO := mustDecodeDocPrepareResp(t, compTimeout.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respTO.Applied || respTO.Status != "degraded" {
		t.Fatalf("timeout mismatch: %+v", respTO)
	}

	// 9. Model error -> valid action_id (degraded).
	compErr, _ := newEnv(outboundcompose.ModeEnforce, &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.CompletionResponse{}, errors.New("provider 503")
	}}, false)
	respErr := mustDecodeDocPrepareResp(t, compErr.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respErr.Applied || respErr.Status != "degraded" {
		t.Fatalf("provider error mismatch: %+v", respErr)
	}

	// 10. Airlock rejection (fabricated URL) -> valid action_id (degraded).
	compAirlock, _ := newEnv(outboundcompose.ModeEnforce, &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(
			`{"text":"## Brief\nSee invented link https://evil.example.invalid/leaked for details."}`,
			false, "doc-model-v1", 50, 25,
		), nil
	}}, false)
	respAL := mustDecodeDocPrepareResp(t, compAirlock.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respAL.Applied || respAL.Status != "degraded" {
		t.Fatalf("airlock reject mismatch: %+v", respAL)
	}

	// 11. ModeShadow -> valid action_id, status="shadow", untouched body.
	compShadow, _ := newEnv(outboundcompose.ModeShadow, okCompleter, false)
	respShadow := mustDecodeDocPrepareResp(t, compShadow.CallDocPrepareTool(t.Context(), "m1", "s1", rawCreate))
	if respShadow.Applied || respShadow.Status != "shadow" || respShadow.FinalDoc != longDraft {
		t.Fatalf("ModeShadow mismatch: %+v", respShadow)
	}

	// 12. Genuine errors: 409 revision conflict & invalid input MUST return IsError=true.
	rawConflict, _ := json.Marshal(map[string]any{
		"raw_body":         longDraft,
		"operation":        "update",
		"base_revision":    "rev-1",
		"current_revision": "rev-2",
	})
	if res := compOK.CallDocPrepareTool(t.Context(), "m1", "s1", rawConflict); !res.IsError || !strings.Contains(res.Content[0].Text, "revision conflict") {
		t.Fatalf("expected revision conflict error, got %+v", res)
	}
	if res := compOK.CallDocPrepareTool(t.Context(), "m1", "s1", json.RawMessage(`{"unknown_field":1}`)); !res.IsError {
		t.Fatalf("expected unknown field rejection, got %+v", res)
	}
	if res := compOK.CallDocPrepareTool(t.Context(), "m1", "s1", json.RawMessage(`{}`)); !res.IsError {
		t.Fatalf("expected empty request rejection, got %+v", res)
	}
}

func TestOutboundDocPreparePhase2ReadbackAndMultiBlockReuseAudit(t *testing.T) {
	now := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	sh := newStubHost(t)
	sh.telemetryDir = t.TempDir()
	host := &docToolTestHost{docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}}

	var llmCalls atomic.Int32
	completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		llmCalls.Add(1)
		return outboundcompose.NewCompletionResponse(
			`{"text":"## Rollout Brief\n\n### Summary\nLatency stays in 10~20ms. See https://docs.example.com/plan.\n\n### Action\nApprove canary rollout."}`,
			false, "doc-model-v1", 80, 30,
		), nil
	}}
	ledger := outboundreceipt.NewActionLedger(outboundreceipt.WithLedgerClock(func() time.Time { return now }))
	comp := New(host, WithClock(func() time.Time { return now }), WithActionLedger(ledger), WithCompleter(completer))

	// Phase 1: prepare document (create) -> issues action_id.
	rawPrepare, _ := json.Marshal(map[string]any{
		"title":     "Rollout Brief",
		"raw_body":  "# Rollout Brief\n\nLong proposal draft detailing latency stays in 10~20ms across canary shards. See https://docs.example.com/plan for full metrics and approve canary rollout.",
		"purpose":   "proposal_review",
		"operation": "create",
	})
	p1 := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawPrepare))
	if llmCalls.Load() != 1 {
		t.Fatalf("Phase 1 LLM calls = %d, want 1", llmCalls.Load())
	}

	observeCLI := func(cmd, resp string) (recorded bool) {
		t.Helper()
		inJSON, _ := json.Marshal(map[string]any{"command": cmd})
		evs, _ := larkgateport.PostToolLarkWriteEvents("Bash", inJSON, []byte(resp), "s1")
		if len(evs) == 0 {
			t.Fatalf("expected PostToolLarkWriteEvents for %q", cmd)
		}
		for _, ev := range evs {
			rawEv, _ := json.Marshal(ev)
			if rec, _ := comp.RecordNodeWriteBypassAudit(rawEv); rec {
				recorded = true
			}
		}
		return recorded
	}

	// Redline #4: 3 sequential block writes sharing the SAME action_id (inline, export, env).
	if observeCLI(`PERSONA_OUTBOUND_ACTION_ID=`+string(p1.ActionID)+` lark-cli docs +create --title 'Rollout Brief'`, `{"exit_code":0,"stdout":"{\"document_id\":\"doxcnMultiBlock1\"}"}`) {
		t.Fatal("write #1 (+create) with valid action_id falsely recorded as uncovered_bypass")
	}
	now = now.Add(2 * time.Minute)
	if observeCLI(`export PERSONA_OUTBOUND_ACTION_ID=`+string(p1.ActionID)+`; lark-cli docs +block-replace --doc doxcnMultiBlock1 --xml '<p>part 1</p>'`, `{"exit_code":0}`) {
		t.Fatal("write #2 (+block-replace via export) falsely recorded as uncovered_bypass")
	}
	now = now.Add(2 * time.Minute)
	if observeCLI(`env PERSONA_OUTBOUND_ACTION_ID=`+string(p1.ActionID)+` lark-cli docs +update --doc https://team.feishu.cn/docx/doxcnMultiBlock1 --markdown 'part 2'`, `{"exit_code":0}`) {
		t.Fatal("write #3 (+update via env with URL) falsely recorded as uncovered_bypass")
	}
	snap := ledger.CoverageSnapshot()
	if snap.TotalEligibleExternal() != 1 || snap.CoveredCount() != 1 || snap.UncoveredBypassCount() != 0 {
		t.Fatalf("after 3 sequential writes: total=%d covered=%d bypass=%d (want 1, 1, 0)",
			snap.TotalEligibleExternal(), snap.CoveredCount(), snap.UncoveredBypassCount())
	}

	// Phase 2 readback verify with 0 extra LLM calls requires non-empty raw_body.
	rawP2, _ := json.Marshal(map[string]any{
		"action_id":       p1.ActionID,
		"raw_body":        p1.FinalDoc,
		"written_content": p1.FinalDoc,
		"readback_format": "markdown",
	})
	p2 := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawP2))
	if llmCalls.Load() != 1 || p2.Status != "readback_verified" || p2.ReadbackVerdict == nil || !p2.ReadbackVerdict.OK {
		t.Fatalf("Phase 2 readback mismatch: calls=%d resp=%+v", llmCalls.Load(), p2)
	}

	// Negative fail-closed tests on a fresh receipt (PlatformOutcome == PlatformNone):
	// Phase 2 with empty/missing raw_body and nil/empty intent MUST be rejected with an explicit
	// validation error and MUST NEVER report readback_verified or record PlatformSent.
	pFresh := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawPrepare))
	callsBeforeNeg := llmCalls.Load()
	if rec, ok := ledger.Get(string(pFresh.ActionID)); !ok || rec.PlatformOutcome() != outboundreceipt.PlatformNone {
		t.Fatalf("fresh Phase 1 receipt must start at PlatformNone, got ok=%v outcome=%s", ok, rec.PlatformOutcome())
	}
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{
			name: "missing_raw_body_no_intent",
			body: map[string]any{
				"action_id":       pFresh.ActionID,
				"written_content": "## Rollout Brief\nClean content without expected doc.",
				"readback_format": "markdown",
			},
		},
		{
			name: "whitespace_raw_body_no_intent",
			body: map[string]any{
				"action_id":       pFresh.ActionID,
				"raw_body":        "   \n\t  ",
				"written_content": "## Rollout Brief\nClean content.",
				"readback_format": "markdown",
			},
		},
		{
			name: "empty_raw_body_empty_intent_object",
			body: map[string]any{
				"action_id":       pFresh.ActionID,
				"raw_body":        "",
				"intent":          map[string]any{},
				"written_content": "## Rollout Brief\nClean content.",
			},
		},
		{
			name: "empty_raw_body_purpose_only_intent",
			body: map[string]any{
				"action_id":       pFresh.ActionID,
				"intent":          map[string]any{"purpose": "review"},
				"written_content": "## Rollout Brief\nClean content.",
			},
		},
		{
			name: "empty_raw_body_explicit_intent_reusing_existing_action_id",
			body: map[string]any{
				"action_id":       pFresh.ActionID,
				"intent":          map[string]any{"purpose": "review", "disclosable_facts": []string{"Latency stays in 10~20ms."}},
				"written_content": "## Rollout Brief\nClean content.",
			},
		},
	} {
		rawNeg, _ := json.Marshal(tc.body)
		resNeg := comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawNeg)
		if !resNeg.IsError {
			t.Fatalf("%s: expected error for Phase 2 without expected doc, got %+v", tc.name, resNeg)
		}
		if len(resNeg.Content) == 0 || strings.Contains(resNeg.Content[0].Text, "readback_verified") {
			t.Fatalf("%s: unexpected error payload: %+v", tc.name, resNeg)
		}
		if llmCalls.Load() != callsBeforeNeg {
			t.Fatalf("%s: rejected Phase 2 burned LLM calls (%d -> %d)", tc.name, callsBeforeNeg, llmCalls.Load())
		}
		if rec, ok := ledger.Get(string(pFresh.ActionID)); !ok || rec.PlatformOutcome() != outboundreceipt.PlatformNone {
			t.Fatalf("%s: rejected Phase 2 mutated PlatformOutcome to %s", tc.name, rec.PlatformOutcome())
		}
	}

	// Real mismatch against expected raw_body warns instead of falsely claiming readback_verified.
	rawWarn, _ := json.Marshal(map[string]any{
		"action_id":       pFresh.ActionID,
		"raw_body":        pFresh.FinalDoc,
		"written_content": "## Rollout Brief\n\n### Summary\nLatency stays in 10–20ms without link.\n\n### Action\nApprove canary rollout.",
		"readback_format": "markdown",
	})
	pWarn := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawWarn))
	if llmCalls.Load() != callsBeforeNeg || pWarn.Status != "readback_warned" || pWarn.ReadbackVerdict == nil || pWarn.ReadbackVerdict.OK {
		t.Fatalf("Phase 2 mismatch should warn: calls=%d resp=%+v", llmCalls.Load(), pWarn)
	}

	// Valid Phase 2 with non-empty raw_body succeeds (0 extra LLM calls) and settles PlatformSent.
	rawFreshOK, _ := json.Marshal(map[string]any{
		"action_id":       pFresh.ActionID,
		"raw_body":        pFresh.FinalDoc,
		"written_content": pFresh.FinalDoc,
		"readback_format": "markdown",
	})
	pFreshOK := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawFreshOK))
	if llmCalls.Load() != callsBeforeNeg || pFreshOK.Status != "readback_verified" || pFreshOK.ReadbackVerdict == nil || !pFreshOK.ReadbackVerdict.OK {
		t.Fatalf("valid Phase 2 readback mismatch: calls=%d resp=%+v", llmCalls.Load(), pFreshOK)
	}
	if rec, ok := ledger.Get(string(pFresh.ActionID)); !ok || rec.PlatformOutcome() != outboundreceipt.PlatformSent {
		t.Fatalf("valid Phase 2 readback did not settle PlatformSent: ok=%v outcome=%s", ok, rec.PlatformOutcome())
	}

	// Valid 1-step compose + readback using structured intent (without action_id) succeeds.
	rawIntentRB, _ := json.Marshal(map[string]any{
		"title":     "Rollout Brief",
		"operation": "create",
		"intent": map[string]any{
			"purpose":           "review",
			"requested_action":  "Approve canary rollout.",
			"disclosable_facts": []string{"Latency stays in 10~20ms."},
			"refs":              []map[string]any{{"id": "PLAN-1", "title": "Plan", "url": "https://docs.example.com/plan"}},
		},
		"written_content": pFresh.FinalDoc,
		"readback_format": "markdown",
	})
	pIntentRB := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawIntentRB))
	if !pIntentRB.Applied || pIntentRB.ReadbackVerdict == nil || !pIntentRB.ReadbackVerdict.OK {
		t.Fatalf("1-step intent + readback mismatch: %+v", pIntentRB)
	}

	// Non-synthesizing & evicted-action_id paths MUST reject intent + written_content + empty raw_body
	// with 0 LLM calls, 0 new receipts, and 0 PlatformSent stamps.
	explicitIntent := map[string]any{
		"purpose":           "review",
		"requested_action":  "Approve canary rollout.",
		"disclosable_facts": []string{"Latency stays in 10~20ms."},
	}
	evictedID := "obe_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	for _, tc := range []struct {
		name           string
		mode           outboundcompose.Mode
		sessionPrivate bool
		body           map[string]any
	}{
		{
			name: "mode_shadow_intent_written_empty_raw_body",
			mode: outboundcompose.ModeShadow,
			body: map[string]any{
				"title":           "Shadow Readback",
				"operation":       "create",
				"intent":          explicitIntent,
				"written_content": "## Shadow\nUnverified remote text.",
			},
		},
		{
			name: "verbatim_intent_written_empty_raw_body",
			mode: outboundcompose.ModeEnforce,
			body: map[string]any{
				"title":           "Verbatim Readback",
				"operation":       "create",
				"verbatim":        true,
				"intent":          explicitIntent,
				"written_content": "## Verbatim\nUnverified remote text.",
			},
		},
		{
			name: "user_edited_intent_written_empty_raw_body",
			mode: outboundcompose.ModeEnforce,
			body: map[string]any{
				"title":           "UserEdited Readback",
				"operation":       "create",
				"user_edited":     true,
				"intent":          explicitIntent,
				"written_content": "## Edited\nUnverified remote text.",
			},
		},
		{
			name:           "owner_private_intent_written_empty_raw_body",
			mode:           outboundcompose.ModeEnforce,
			sessionPrivate: true,
			body: map[string]any{
				"title":           "Private Readback",
				"operation":       "create",
				"intent":          explicitIntent,
				"written_content": "## Private\nUnverified remote text.",
			},
		},
		{
			name: "evicted_action_id_intent_written_empty_raw_body",
			mode: outboundcompose.ModeEnforce,
			body: map[string]any{
				"title":           "Evicted Readback",
				"operation":       "create",
				"action_id":       evictedID,
				"intent":          explicitIntent,
				"written_content": "## Evicted\nUnverified remote text.",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var subCalls atomic.Int32
			subComp := New(
				&docToolTestHost{
					docBriefStubHost: &docBriefStubHost{stubHost: newStubHost(t), docBriefMode: tc.mode},
					sessionPrivate:   func(_, _, _ string) bool { return tc.sessionPrivate },
				},
				WithClock(func() time.Time { return now }),
				WithActionLedger(outboundreceipt.NewActionLedger(outboundreceipt.WithLedgerClock(func() time.Time { return now }))),
				WithCompleter(&funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					subCalls.Add(1)
					return outboundcompose.NewCompletionResponse(`{"text":"should never run"}`, false, "doc-model-v1", 10, 10), nil
				}}),
			)
			raw, _ := json.Marshal(tc.body)
			res := subComp.CallDocPrepareTool(t.Context(), "m1", "s1", raw)
			if !res.IsError {
				t.Fatalf("%s: expected IsError=true, got %+v", tc.name, res)
			}
			if subCalls.Load() != 0 {
				t.Fatalf("%s: burned %d LLM calls, want 0", tc.name, subCalls.Load())
			}
			if _, exists := subComp.ActionLedger().Get(evictedID); exists {
				t.Fatalf("%s: inserted spurious ActionReceipt for evicted action_id", tc.name)
			}
			if snap := subComp.ActionLedger().CoverageSnapshot(); snap.TotalEligibleExternal() != 0 || snap.CoveredCount() != 0 || snap.UncoveredBypassCount() != 0 {
				t.Fatalf("%s: mutated ActionLedger snapshot=%+v", tc.name, snap)
			}
		})
	}

	// Reusing p1.ActionID on a DIFFERENT document target MUST be caught as uncovered_bypass!
	if !observeCLI(`PERSONA_OUTBOUND_ACTION_ID=`+string(p1.ActionID)+` lark-cli docs +update --doc doxcnDifferentDoc2`, `{"exit_code":0}`) {
		t.Fatal("cross-document target reuse must be recorded as uncovered_bypass")
	}

	// Verbatim=true prepared action_id MUST NOT be misclassified as uncovered_bypass.
	rawVerb, _ := json.Marshal(map[string]any{
		"title":     "Verbatim Notes",
		"raw_body":  "Exact literal content.",
		"operation": "update",
		"verbatim":  true,
		"doc_key":   "doxcnVerbatimDoc3",
	})
	pVerb := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawVerb))
	if observeCLI(`PERSONA_OUTBOUND_ACTION_ID=`+string(pVerb.ActionID)+` lark-cli docs +update --doc doxcnVerbatimDoc3`, `{"exit_code":0}`) {
		t.Fatal("legitimate verbatim prepared doc write falsely recorded as uncovered_bypass")
	}

	// Forged action_id and IM-channel action_id MUST still be caught as uncovered_bypass!
	if !observeCLI(`PERSONA_OUTBOUND_ACTION_ID=obe_deadbeefdeadbeefdeadbeefdeadbeef lark-cli docs +update --doc doxcnForge4`, `{"exit_code":0}`) {
		t.Fatal("forged action_id must be recorded as uncovered_bypass")
	}
	imID := ledger.BeginAction("", "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	if !observeCLI(`PERSONA_OUTBOUND_ACTION_ID=`+imID+` lark-cli docs +update --doc doxcnCrossIM5`, `{"exit_code":0}`) {
		t.Fatal("IM-channel action_id used on doc write must be recorded as uncovered_bypass")
	}
	snapFinal := ledger.CoverageSnapshot()
	// Bypass count = 3 (cross-doc target + forged + cross-IM); verbatim did NOT add a bypass!
	if snapFinal.UncoveredBypassCount() != 3 {
		t.Fatalf("final UncoveredBypassCount = %d, want 3 (snap=%+v)", snapFinal.UncoveredBypassCount(), snapFinal)
	}
	if recVerb, ok := ledger.Get(string(pVerb.ActionID)); !ok || recVerb.CoveredByPrimitive() || recVerb.PlatformOutcome() != outboundreceipt.PlatformSent {
		t.Fatalf("verbatim receipt state mismatch: ok=%v covered=%v plat=%s", ok, recVerb.CoveredByPrimitive(), recVerb.PlatformOutcome())
	}
}

func TestOutboundDocPreparePrivacyGateHashFoldingAndShadowMultiBlock(t *testing.T) {
	now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

	// P1-1: Restricted space without active Todo AND privacy-flagged drafts MUST force
	// PrivacyOwnerPrivate (0 external LLM calls) while still issuing valid obe_<32hex> action_id.
	t.Run("privacy_gate_restricted_session_and_privacy_signal", func(t *testing.T) {
		var llmCalls atomic.Int32
		completer := &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			llmCalls.Add(1)
			return outboundcompose.NewCompletionResponse(`{"text":"should never run"}`, false, "doc-model", 10, 10), nil
		}}
		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		host := &docToolTestHost{
			docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce},
			sessionPrivate: func(_, session, _ string) bool {
				return session == "sess-restricted-no-todo"
			},
		}
		comp := New(host, WithClock(func() time.Time { return now }), WithCompleter(completer))

		// (a) Restricted session with NO active Todo.
		rawRestricted, _ := json.Marshal(map[string]any{
			"title":     "Personal Finance Plan",
			"raw_body":  "# Plan\n\nLong enough draft describing quarterly allocation goals and cash reserve targets across accounts so eligibility would normally pass without privacy gating.",
			"purpose":   "proposal_review",
			"operation": "create",
		})
		respSess := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "sess-restricted-no-todo", rawRestricted))
		if respSess.Applied || llmCalls.Load() != 0 {
			t.Fatalf("restricted session without Todo leaked to LLM: calls=%d resp=%+v", llmCalls.Load(), respSess)
		}

		// (b) Unrestricted session whose draft carries an explicit privacy signal (credential/SSN/secret).
		rawPrivSignal, _ := json.Marshal(map[string]any{
			"title":     "Incident Draft",
			"raw_body":  "# Notes\n\nPlease do not share this password=supersecretvalue123 or private api key outside the owner's vault; long enough body to pass length eligibility checks cleanly.",
			"purpose":   "proposal_review",
			"operation": "create",
		})
		respSig := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "sess-normal", rawPrivSignal))
		if respSig.Applied || llmCalls.Load() != 0 {
			t.Fatalf("privacy-signal draft leaked to LLM: calls=%d resp=%+v", llmCalls.Load(), respSig)
		}

		// (c) Privacy signal hidden inside structured intent disclosable_facts.
		rawIntentPriv, _ := json.Marshal(map[string]any{
			"title":     "Intent Draft",
			"operation": "create",
			"intent": map[string]any{
				"purpose":           "review",
				"requested_action":  "Review credentials",
				"disclosable_facts": []string{"Rotating bearer token sk-proj-0123456789abcdefghijklmnopqrstuvwxyz0123456789"},
			},
		})
		respIntent := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "sess-normal", rawIntentPriv))
		if respIntent.Applied || llmCalls.Load() != 0 {
			t.Fatalf("privacy-signal structured intent leaked to LLM: calls=%d resp=%+v", llmCalls.Load(), respIntent)
		}
	})

	// P1-2: /docs/<tok>, --doc <tok>, /docx/<tok>, and /open-apis/doc/v2/<tok>/batch_update (with
	// empty doc_ref) MUST fold onto the same canonical target hash while different tokens still fail.
	t.Run("target_hash_namespace_folding_and_path_fallback", func(t *testing.T) {
		hDocsURL := hashDocTargetForClaim("https://team.feishu.cn/docs/doccnFoldTok1")
		hDocxURL := hashDocTargetForClaim("https://team.feishu.cn/docx/doccnFoldTok1")
		hBareTok := hashDocTargetForClaim("doccnFoldTok1")
		hOther := hashDocTargetForClaim("doccnDifferent2")
		if hDocsURL == "" || hDocsURL != hDocxURL || hDocsURL != hBareTok {
			t.Fatalf("namespace folding mismatch: docsURL=%q docxURL=%q bare=%q", hDocsURL, hDocxURL, hBareTok)
		}
		if hOther == "" || hOther == hDocsURL {
			t.Fatalf("different doc token collided: other=%q docsURL=%q", hOther, hDocsURL)
		}

		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		host := &docToolTestHost{docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}}
		ledger := outboundreceipt.NewActionLedger(outboundreceipt.WithLedgerClock(func() time.Time { return now }))
		comp := New(host, WithClock(func() time.Time { return now }), WithActionLedger(ledger))

		rawPrep, _ := json.Marshal(map[string]any{
			"title":     "Legacy Alias Doc",
			"raw_body":  "Exact literal content.",
			"operation": "update",
			"verbatim":  true,
			"doc_key":   "https://team.feishu.cn/docs/doccnFoldTok1",
		})
		p := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawPrep))

		// (1) CLI --doc bare token matches /docs/ pre-bound hash.
		ev1, _ := json.Marshal(map[string]any{
			"command": "lark-cli", "method": "POST", "path": "/docs/+update",
			"doc_ref": "doccnFoldTok1", "outbound_action_id": p.ActionID,
			"let_through": map[string]any{"kind": "observe"},
		})
		if rec, _ := comp.RecordNodeWriteBypassAudit(ev1); rec {
			t.Fatal("--doc bare token should match /docs/<tok> pre-bound target hash")
		}
		// (2) Legacy /open-apis/doc/v2/<tok>/batch_update with EMPTY doc_ref falls back to p.Path!
		ev2, _ := json.Marshal(map[string]any{
			"command": "lark-cli", "method": "PUT", "path": "/open-apis/doc/v2/doccnFoldTok1/batch_update",
			"doc_ref": "", "outbound_action_id": p.ActionID,
			"let_through": map[string]any{"kind": "observe"},
		})
		if rec, _ := comp.RecordNodeWriteBypassAudit(ev2); rec {
			t.Fatal("/open-apis/doc/v2/<tok>/batch_update with empty doc_ref should match via path fallback")
		}
		// (3) Legacy path pointing to a DIFFERENT doc token with empty doc_ref MUST be rejected!
		evWrong, _ := json.Marshal(map[string]any{
			"command": "lark-cli", "method": "PUT", "path": "/open-apis/doc/v2/doccnOtherTok9/batch_update",
			"doc_ref": "", "outbound_action_id": p.ActionID,
			"let_through": map[string]any{"kind": "observe"},
		})
		if rec, _ := comp.RecordNodeWriteBypassAudit(evWrong); !rec {
			t.Fatal("/open-apis/doc/v2/<different>/batch_update with empty doc_ref must be caught as uncovered_bypass")
		}
	})

	// P1-3: 3-block ModeShadow doc write sharing one issued action_id must NOT double-count denominator
	// or record false uncovered_bypass entries, while keeping CoveredCount == 0.
	t.Run("mode_shadow_three_block_write_no_double_count", func(t *testing.T) {
		sh := newStubHost(t)
		sh.telemetryDir = t.TempDir()
		host := &docToolTestHost{docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeShadow}}
		completer := &funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse(`{"text":"## Shadow Brief\n\nConcise summary."}`, false, "doc-model", 60, 20), nil
		}}
		ledger := outboundreceipt.NewActionLedger(outboundreceipt.WithLedgerClock(func() time.Time { return now }))
		comp := New(host, WithClock(func() time.Time { return now }), WithActionLedger(ledger), WithCompleter(completer))

		rawPrep, _ := json.Marshal(map[string]any{
			"title":     "Shadow Spec",
			"raw_body":  "# Shadow Spec\n\nDetailed proposal draft describing multi-block shadow write accounting across sequential document updates with zero phantom bypass inflation.",
			"purpose":   "proposal_review",
			"operation": "create",
		})
		p := mustDecodeDocPrepareResp(t, comp.CallDocPrepareTool(t.Context(), "m1", "s1", rawPrep))
		if p.Status != "shadow" || p.Applied {
			t.Fatalf("expected shadow response, got %+v", p)
		}

		for i, path := range []string{"/docs/+create", "/docs/+block-replace", "/docs/+update"} {
			ev, _ := json.Marshal(map[string]any{
				"command": "lark-cli", "method": "POST", "path": path,
				"doc_ref": "doxcnShadowMulti1", "outbound_action_id": p.ActionID,
				"let_through": map[string]any{"kind": "observe"},
			})
			if rec, _ := comp.RecordNodeWriteBypassAudit(ev); rec {
				t.Fatalf("ModeShadow block write #%d (%s) falsely recorded as uncovered_bypass", i+1, path)
			}
		}
		snap := ledger.CoverageSnapshot()
		if snap.TotalEligibleExternal() != 1 || snap.CoveredCount() != 0 || snap.UncoveredBypassCount() != 0 {
			t.Fatalf("ModeShadow 3-block snapshot = (total=%d covered=%d bypass=%d), want (1, 0, 0)",
				snap.TotalEligibleExternal(), snap.CoveredCount(), snap.UncoveredBypassCount())
		}
	})
}
