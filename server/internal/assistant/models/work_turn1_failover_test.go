package models

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveWorkTurn1BackupTierSameLauncherCrossEngineReadonlyAndExcludeFamilies(t *testing.T) {
	ctx := context.Background()
	s, f := pickerServiceL2(t, map[string]ModelTier{
		"high": {
			Candidates: []TierCandidate{
				{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
				{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
				{Launcher: "gateway-b", Model: "gpt-5"},
			},
			CandidatePolicy: CandidatePolicyOrdered,
		},
		"ro-tier": {
			Candidates: []TierCandidate{
				{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
				{Launcher: "agy", Model: "gemini-4-neon-high"},
				{Launcher: "gateway-b", Model: "gpt-5"},
			},
			CandidatePolicy: CandidatePolicyOrdered,
		},
		"single": {
			Candidates: []TierCandidate{
				{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
			},
		},
	})
	f.launcherList = []proto.Launcher{
		{Name: "gateway-a", Agent: "claude", Source: "zshrc", Model: "vendor/claude-opus-5-5"},
		{Name: "gateway-b", Agent: "codex", Source: "zshrc", Model: "gpt-5"},
		{Name: "agy", Agent: "agy", Source: "agy", Model: "gemini-4-neon-high"},
	}
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
	t0 := time.Now().UTC().Truncate(time.Second)

	reqModel := "vendor/claude-opus-5-5"
	failedSess := proto.Session{
		MachineID:      "server",
		SessionID:      "s-work-1",
		Launcher:       "gateway-a",
		Agent:          "claude",
		Model:          "",
		RequestedModel: &reqModel,
		Status:         proto.StatusDone,
		TurnError:      "API Error: 503 no eligible upstream account is currently available",
		TurnErrorKind:  proto.TurnErrorTransient,
		TurnErrorCode:  proto.TurnErrorUpstreamUnavailable,
		UpdatedAt:      t0,
	}

	// 1. ObserveWorkTurn1UpstreamFailure arms per-model cooldown without poisoning gateway-a LauncherHealth.
	fl, fm := s.ObserveWorkTurn1UpstreamFailure(ctx, "server", failedSess, "", "", t0)
	if fl != "gateway-a" || fm != "vendor/claude-opus-5-5" {
		t.Fatalf("observed = (%q, %q), want (gateway-a, vendor/claude-opus-5-5)", fl, fm)
	}
	if _, bad := s.LauncherUnusable(ctx, "server", "gateway-a"); bad {
		t.Fatal("Turn-1 503 no_account must not poison whole gateway-a LauncherHealth")
	}
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "gateway-a", "", "vendor/claude-opus-5-5", t0.Add(time.Second)); !cooling {
		t.Fatal("failed model did not enter capacity cooldown")
	}

	// 2. Same-launcher sibling model failover: gateway-a/opus -> gateway-a/sonnet.
	baseReq := LaunchResolveReq{
		Draft:      assistantwire.LaunchDraftInput{Machine: "server", Workdir: "/repo", Preset: "high"},
		EntryPoint: "task_plan",
		Caller:     assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	_, _, toL, toM, _, ok := s.ResolveWorkTurn1Backup(ctx, baseReq, "server", fl, fm, false, nil)
	if !ok || toL != "gateway-a" || toM != "vendor/claude-sonnet-5-5" {
		t.Fatalf("same-launcher failover = (%v, %q, %q), want (true, gateway-a, vendor/claude-sonnet-5-5)", ok, toL, toM)
	}

	// 3. ExcludeFamilies=["claude"] skips sibling Claude sonnet and fails over cross-engine to gateway-b (codex/gpt-5).
	_, _, toL, toM, _, ok = s.ResolveWorkTurn1Backup(ctx, baseReq, "server", fl, fm, false, []string{"claude"})
	if !ok || toL != "gateway-b" || toM != "gpt-5" {
		t.Fatalf("exclude_families failover = (%v, %q, %q), want (true, gateway-b, gpt-5)", ok, toL, toM)
	}

	// 4. Readonly=true skips prompt-only agy, clears writable LegacyPermissionMode, and lands on readonly-compatible gateway-b (codex).
	roReq := baseReq
	roReq.Draft.Preset = "ro-tier"
	roReq.Draft.LegacyPermissionMode = "bypassPermissions"
	wire, _, toL, toM, _, ok := s.ResolveWorkTurn1Backup(ctx, roReq, "server", fl, fm, true, nil)
	if !ok || toL != "gateway-b" || toM != "gpt-5" || wire.Capability != "readonly" {
		t.Fatalf("readonly failover = (%v, %q, %q, cap=%q), want (true, gateway-b, gpt-5, readonly)", ok, toL, toM, wire.Capability)
	}

	// 5. ExcludeFamilies never falls back to an excluded family even when all candidates are unavailable (cooling).
	if pick, err := s.PickTierCandidate(ctx, "single", TierFacts{
		Machine: "server", TaskDispatch: true, ExcludeFamilies: []string{"claude"},
	}); err == nil {
		t.Fatalf("PickTierCandidate(single, exclude claude) unexpectedly succeeded with fallback pick=%+v", pick)
	}

	// 6. Single-candidate tier with no healthy alternative returns ok=false.
	singleReq := baseReq
	singleReq.Draft.Preset = "single"
	if _, _, _, _, _, ok := s.ResolveWorkTurn1Backup(ctx, singleReq, "server", fl, fm, false, nil); ok {
		t.Fatal("single-candidate tier must not failover back to the same failed candidate")
	}
	if s.HasWorkTurn1BackupConfig(ctx, "single", false) {
		t.Fatal("HasWorkTurn1BackupConfig(single) = true, want false")
	}
	if !s.HasWorkTurn1BackupConfig(ctx, "high", false) {
		t.Fatal("HasWorkTurn1BackupConfig(high) = false, want true")
	}
}

func TestResolveWorkTurn1BackupPurposeFallbacks(t *testing.T) {
	ctx := context.Background()
	s, f, now, _ := newLauncherBackupTestHub(t)
	withRootHostL2(f)

	f.mu.Lock()
	f.zshrc["server"] = append(f.zshrc["server"],
		proto.Launcher{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
		proto.Launcher{Name: "gateway-b", Agent: "codex", Source: "zshrc", Assistant: true, Model: "gpt-5"},
	)
	f.launcherList = f.zshrc["server"]
	f.mu.Unlock()
	_ = s.ZshrcLaunchers(ctx, true)

	if res := modelRequest(s, http.MethodPut, PurposeReviewCode,
		`{"revision":0,"provider":"launcher.gateway-a","model":"vendor/claude-opus-5-5","fallbacks":[{"provider":"launcher.gateway-b","model":"gpt-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT %s: %d %s", PurposeReviewCode, res.Code, res.Body.String())
	}
	if s.HasWorkTurn1BackupConfig(ctx, "", false) {
		t.Fatal("HasWorkTurn1BackupConfig(\"\", readonly=false) must ignore PurposeReviewCode when agent.new has no fallbacks")
	}
	if !s.HasWorkTurn1BackupConfig(ctx, "", true) {
		t.Fatal("HasWorkTurn1BackupConfig(\"\", readonly=true) must recognize PurposeReviewCode fallbacks")
	}
	roOnlyReq := LaunchResolveReq{
		Draft:      assistantwire.LaunchDraftInput{Machine: "server", Workdir: "/repo", LegacyPermissionMode: "bypassPermissions"},
		EntryPoint: "agent_start",
		Caller:     assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	if wire, _, toL, toM, _, ok := s.ResolveWorkTurn1Backup(ctx, roOnlyReq, "server", "gateway-a", "vendor/claude-opus-5-5", true, nil); !ok || toL != "gateway-b" || toM != "gpt-5" || wire.Capability != "readonly" {
		t.Fatalf("readonly PurposeReviewCode fallback = (%v, %q, %q, cap=%q), want (true, gateway-b, gpt-5, readonly)", ok, toL, toM, wire.Capability)
	}

	if res := modelRequest(s, http.MethodPut, "agent.new",
		`{"revision":0,"provider":"launcher.gateway-a","model":"vendor/claude-opus-5-5","fallbacks":[{"provider":"launcher.gateway-a","model":"vendor/claude-sonnet-5-5"},{"provider":"launcher.gateway-b","model":"gpt-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT agent.new: %d %s", res.Code, res.Body.String())
	}
	if !s.HasWorkTurn1BackupConfig(ctx, "", false) {
		t.Fatal("HasWorkTurn1BackupConfig(\"\", false) = false with agent.new fallbacks configured")
	}
	// Non-tier initial launch honors ExcludeFamilies by selecting the first non-excluded agent.new candidate.
	nonTierReq := LaunchResolveReq{
		Draft:           assistantwire.LaunchDraftInput{Machine: "server", Workdir: "/repo"},
		EntryPoint:      "task_plan",
		TaskDispatch:    true,
		ExcludeFamilies: []string{"claude"},
		Caller:          assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	if wire, _, err := s.ResolveTaskPlacement(ctx, nonTierReq); err != nil || wire.LegacyLauncher != "gateway-b" || wire.EffectiveModel() != "gpt-5" {
		t.Fatalf("non-tier ExcludeFamilies initial launch = (%q, %q, err=%v), want (gateway-b, gpt-5, nil)", wire.LegacyLauncher, wire.EffectiveModel(), err)
	}

	t0 := *now
	sess := proto.Session{
		MachineID:     "server",
		SessionID:     "s-purpose-529",
		Launcher:      "gateway-a",
		Agent:         "claude",
		Model:         "vendor/claude-opus-5-5",
		Status:        proto.StatusDone,
		TurnError:     "API Error: 529 overloaded_error",
		TurnErrorKind: proto.TurnErrorTransient,
		UpdatedAt:     t0,
	}
	fl, fm := s.ObserveWorkTurn1UpstreamFailure(ctx, "server", sess, "", "", t0)

	req := LaunchResolveReq{
		Draft:      assistantwire.LaunchDraftInput{Machine: "server", Workdir: "/repo"},
		EntryPoint: "agent_start",
		Caller:     assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	// First picks same-launcher sibling sonnet from agent.new fallbacks.
	_, _, toL, toM, _, ok := s.ResolveWorkTurn1Backup(ctx, req, "server", fl, fm, false, nil)
	if !ok || toL != "gateway-a" || toM != "vendor/claude-sonnet-5-5" {
		t.Fatalf("purpose fallback = (%v, %q, %q), want (true, gateway-a, vendor/claude-sonnet-5-5)", ok, toL, toM)
	}
	// With ExcludeFamilies=["claude"], skips sibling sonnet and picks cross-engine gateway-b/gpt-5.
	_, _, toL, toM, _, ok = s.ResolveWorkTurn1Backup(ctx, req, "server", fl, fm, false, []string{"claude"})
	if !ok || toL != "gateway-b" || toM != "gpt-5" {
		t.Fatalf("purpose fallback exclude claude = (%v, %q, %q), want (true, gateway-b, gpt-5)", ok, toL, toM)
	}
}
