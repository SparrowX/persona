package models

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGatewayCatalogWindowSuffixMatching(t *testing.T) {
	messagesLauncher := func(catalog ...string) StoredLauncher {
		return StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:      "example-gateway",
				Kind:      "launcher",
				API:       "messages",
				Auth:      "bearer",
				BaseURL:   "https://gateway.example.com",
				Model:     "org/claude-opus-4-6",
				OpusModel: "org/claude-opus-4-6",
			},
			GatewayCatalog: gatewayCatalogForTest(catalog...),
		}
	}

	t.Run("messages catalog with 1m suffix admits bare and mixed-case configured models", func(t *testing.T) {
		l := messagesLauncher("org/claude-opus-4-6[1m]")
		for _, id := range []string{"org/claude-opus-4-6", "Org/Claude-Opus-4-6", " org/claude-opus-4-6 ", "org/claude-opus-4-6[1M]", "opus", "opus[1m]"} {
			if checked, unlisted := UnlistedGatewayModel(l, id); unlisted {
				t.Errorf("UnlistedGatewayModel(%q) = (%q, true), want listed", id, checked)
			}
		}
		if matched, ok := gatewayCatalogMatchedModel(l, "org/claude-opus-4-6"); !ok || matched != "org/claude-opus-4-6[1m]" {
			t.Errorf("gatewayCatalogMatchedModel(bare vs [1m] catalog) = (%q, %v), want (%q, true)", matched, ok, "org/claude-opus-4-6[1m]")
		}
		if matched, ok := gatewayCatalogMatchedModel(l, "Org/Claude-Opus-4-6[1M]"); !ok || matched != "org/claude-opus-4-6[1m]" {
			t.Errorf("gatewayCatalogMatchedModel(mixed-case [1M] vs [1m] catalog) = (%q, %v), want (%q, true)", matched, ok, "org/claude-opus-4-6[1m]")
		}
		_, unlisted := reconcileGatewayCatalog(l, []string{"org/claude-opus-4-6", "Org/Claude-Opus-4-6", "opus", "opus[1m]"})
		if len(unlisted) != 0 {
			t.Errorf("reconcileGatewayCatalog unlisted = %v, want empty", unlisted)
		}

		// Node rows using the bare ID survive when the reconciled catalog carries the [1m] ID.
		withCatalog := l
		withCatalog.Models = []proto.ProviderModel{{ID: "org/claude-opus-4-6[1m]"}}
		kept := gatewayLauncherModelRows(proto.LauncherModels{
			Agent: "claude",
			Models: []proto.AgentModel{
				{ID: "org/claude-opus-4-6"},
				{ID: "opus", Resolved: "org/claude-opus-4-6"},
				{ID: "org/retired-model"},
			},
		}, withCatalog)
		var keptIDs []string
		for _, m := range kept.Models {
			keptIDs = append(keptIDs, m.ID)
		}
		if !slices.Equal(keptIDs, []string{"org/claude-opus-4-6", "opus"}) {
			t.Errorf("gatewayLauncherModelRows kept = %v, want [org/claude-opus-4-6 opus]", keptIDs)
		}
	})

	t.Run("messages bare catalog admits mixed-case 1m configured models", func(t *testing.T) {
		l := messagesLauncher("Org/Claude-Opus-4-6")
		l.Model = "org/claude-opus-4-6[1m]"
		l.OpusModel = "org/claude-opus-4-6[1M]"
		for _, id := range []string{"", "org/claude-opus-4-6[1m]", "org/claude-opus-4-6[1M]", "ORG/CLAUDE-OPUS-4-6", "opus"} {
			if checked, unlisted := UnlistedGatewayModel(l, id); unlisted {
				t.Errorf("UnlistedGatewayModel(%q) = (%q, true), want listed", id, checked)
			}
		}
		if matched, ok := gatewayCatalogMatchedModel(l, "org/claude-opus-4-6[1M]"); !ok || matched != "Org/Claude-Opus-4-6[1m]" {
			t.Errorf("gatewayCatalogMatchedModel(mixed-case [1M] vs bare catalog) = (%q, %v), want (%q, true)", matched, ok, "Org/Claude-Opus-4-6[1m]")
		}
		_, unlisted := reconcileGatewayCatalog(l, []string{"org/claude-opus-4-6[1m]", "org/claude-opus-4-6[1M]", "opus"})
		if len(unlisted) != 0 {
			t.Errorf("reconcileGatewayCatalog unlisted = %v, want empty", unlisted)
		}
	})

	t.Run("negative controls keep absent, cross-route, disabled-1m, non-messages, and non-chat models unlisted", func(t *testing.T) {
		l := messagesLauncher("vendor-a/claude-opus-4-6", "vendor-a/claude-sonnet-4-6[1m]", "whisper-1", "text-embedding-3-large")
		for _, absent := range []string{
			"vendor-a/retired-model",
			"vendor-a/retired-model[1m]",
			"vendor-b/claude-opus-4-6",
			"vendor-b/claude-sonnet-4-6",
			"claude-opus-4-6",
			"claude-sonnet-4-6",
			"[1m]",
			"whisper-1",
			"whisper-1[1m]",
			"text-embedding-3-large",
		} {
			if _, unlisted := UnlistedGatewayModel(l, absent); !unlisted {
				t.Errorf("UnlistedGatewayModel(%q) = listed, want unlisted", absent)
			}
			if _, ok := gatewayCatalogMatchedModel(l, absent); ok {
				t.Errorf("gatewayCatalogMatchedModel(%q) matched, want false", absent)
			}
		}
		_, unlisted := reconcileGatewayCatalog(l, []string{"vendor-a/retired-model", "vendor-b/claude-opus-4-6", "claude-sonnet-4-6"})
		for _, want := range []string{"vendor-a/retired-model", "vendor-b/claude-opus-4-6", "claude-sonnet-4-6"} {
			if !slices.Contains(unlisted, want) {
				t.Errorf("reconcileGatewayCatalog unlisted = %v, missing %q", unlisted, want)
			}
		}

		// Opting out of [1m] blocks suffix equivalence in both directions.
		no1M := messagesLauncher("org/claude-opus-4-6", "org/claude-sonnet-4-6[1m]")
		no1M.DisableOneMillionSuffix = true
		if _, unlisted := UnlistedGatewayModel(no1M, "org/claude-opus-4-6[1m]"); !unlisted {
			t.Error("DisableOneMillionSuffix allowed [1m] against bare catalog entry")
		}
		if _, unlisted := UnlistedGatewayModel(no1M, "org/claude-sonnet-4-6"); !unlisted {
			t.Error("DisableOneMillionSuffix allowed bare ID against [1m] catalog entry")
		}
		if _, ok := gatewayCatalogMatchedModel(no1M, "org/claude-sonnet-4-6"); ok {
			t.Error("gatewayCatalogMatchedModel matched bare ID against [1m] when DisableOneMillionSuffix is true")
		}

		// Non-Messages launchers never equate bare and [1m] IDs in either direction.
		for _, nonMessages := range []StoredLauncher{
			{ManagedLauncher: proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", API: "responses"}, GatewayCatalog: gatewayCatalogForTest("gpt-5", "gpt-5-pro[1m]")},
			{ManagedLauncher: proto.ManagedLauncher{Name: "chat-api", Kind: "api", API: "chat"}, GatewayCatalog: gatewayCatalogForTest("gpt-5", "gpt-5-pro[1m]")},
			{ManagedLauncher: proto.ManagedLauncher{Name: "resp-api", Kind: "api", API: "responses"}, GatewayCatalog: gatewayCatalogForTest("gpt-5", "gpt-5-pro[1m]")},
		} {
			if _, unlisted := UnlistedGatewayModel(nonMessages, "gpt-5[1m]"); !unlisted {
				t.Errorf("%s allowed [1m] against bare catalog entry", nonMessages.Name)
			}
			if _, unlisted := UnlistedGatewayModel(nonMessages, "gpt-5-pro"); !unlisted {
				t.Errorf("%s allowed bare ID against [1m] catalog entry", nonMessages.Name)
			}
		}
	})
}

func TestUnlistedGatewayCandidatePreservesDirectlyListedModel(t *testing.T) {
	t.Run("stale node 1m row does not mark bare listed candidate unlisted when 1m suffix is disabled", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{{Name: "bare-gw", Agent: "claude", Model: "org/other-default"}}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "org/chat-model[1m]", Default: true}},
			}, nil
		})
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:                    "bare-gw",
				Kind:                    "launcher",
				API:                     "messages",
				BaseURL:                 "https://gateway.example.com",
				Model:                   "org/other-default",
				Models:                  []proto.ProviderModel{{ID: "org/other-default"}},
				DisableOneMillionSuffix: true,
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "org/other-default"},
					{ID: "org/chat-model"},
				},
			},
		})
		if checked, unlisted := s.UnlistedGatewayCandidate(context.Background(), "server", "bare-gw", "org/chat-model"); unlisted {
			t.Fatalf("UnlistedGatewayCandidate(bare listed model with stale [1m] node row) = (%q, true), want listed", checked)
		}
		profile := &ModelProfile{ID: "bare", Tiers: map[string]ModelTier{
			"core": {Launcher: "bare-gw", Model: "org/chat-model"},
		}}
		pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profile})
		if err != nil {
			t.Fatalf("PickTierCandidate refused directly listed bare model: %v", err)
		}
		if got := pick.Tier.First(); got.Launcher != "bare-gw" || got.Model != "org/chat-model" {
			t.Fatalf("selected candidate = %+v, want bare-gw / org/chat-model", got)
		}
	})

	t.Run("stale node bare echo does not mark prefixed listed candidate unlisted", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{{Name: "prefixed-gw", Agent: "claude", Model: "vendor/other-default"}}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "chat-model", Default: true}},
			}, nil
		})
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "prefixed-gw",
				Kind:    "launcher",
				API:     "messages",
				BaseURL: "https://gateway.example.com",
				Model:   "vendor/other-default",
				Models:  []proto.ProviderModel{{ID: "vendor/other-default"}},
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "vendor/other-default"},
					{ID: "vendor/chat-model"},
				},
			},
		})
		if checked, unlisted := s.UnlistedGatewayCandidate(context.Background(), "server", "prefixed-gw", "vendor/chat-model"); unlisted {
			t.Fatalf("UnlistedGatewayCandidate(prefixed listed model with bare node echo) = (%q, true), want listed", checked)
		}
	})

	t.Run("tier picker selects bare candidate when messages gateway catalog lists 1m variant", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{{Name: "gw-1m", Agent: "claude", Model: "org/other-default"}}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{
				Agent:  "claude",
				Models: []proto.AgentModel{{ID: "default", Default: true, Resolved: "org/other-default"}},
			}, nil
		})
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "gw-1m",
				Kind:    "launcher",
				API:     "messages",
				BaseURL: "https://gateway.example.com",
				Model:   "org/other-default",
				Models:  []proto.ProviderModel{{ID: "org/other-default"}},
			},
			GatewayCatalog: &gatewayModelCatalog{
				SyncedAt: time.Now().UTC(),
				Models: []proto.ProviderModel{
					{ID: "org/other-default"},
					{ID: "org/claude-opus-4-6[1m]"},
				},
			},
		})
		profile := &ModelProfile{ID: "window-match", Tiers: map[string]ModelTier{
			"core": {Candidates: []TierCandidate{
				{Launcher: "gw-1m", Model: "org/retired-model"},
				{Launcher: "gw-1m", Model: "org/claude-opus-4-6"},
			}},
		}}
		pick, err := s.PickTierCandidate(context.Background(), "core", TierFacts{Machine: "server", Profile: profile})
		if err != nil {
			t.Fatalf("PickTierCandidate failed on bare candidate matching [1m] catalog entry: %v", err)
		}
		if got := pick.Tier.First(); got.Launcher != "gw-1m" || got.Model != "org/claude-opus-4-6[1m]" {
			t.Fatalf("selected candidate = %+v, want gw-1m / org/claude-opus-4-6[1m]", got)
		}
	})
}

func TestGatewayCatalogWindowMatchingProperties(t *testing.T) {
	chatIDGen := rapid.Custom(func(t *rapid.T) string {
		prefix := rapid.SampledFrom([]string{"", "org/", "vendor/", "acme/team/"}).Draw(t, "prefix")
		family := rapid.SampledFrom([]string{"claude-opus", "claude-sonnet", "claude-haiku", "gemini-pro", "gpt-5", "kimi-k2"}).Draw(t, "family")
		ver := rapid.SampledFrom([]string{"-4-6", "-5-2", "-20260501", ""}).Draw(t, "ver")
		return prefix + family + ver
	})
	varyCase := func(t *rapid.T, s, label string) string {
		mode := rapid.IntRange(0, 2).Draw(t, label)
		switch mode {
		case 1:
			return strings.ToUpper(s)
		case 2:
			return strings.ToLower(s)
		default:
			return s
		}
	}
	suffixGen := func(t *rapid.T, label string) string {
		return rapid.SampledFrom([]string{"", "[1m]", "[1M]"}).Draw(t, label)
	}

	rapid.Check(t, func(t *rapid.T) {
		catBase := chatIDGen.Draw(t, "catBase")
		catSuffix := suffixGen(t, "catSuffix")
		catID := varyCase(t, catBase, "catCase") + catSuffix

		sameBase := rapid.Bool().Draw(t, "sameBase")
		queryBase := catBase
		if !sameBase {
			queryBase = chatIDGen.Draw(t, "otherBase")
		}
		querySuffix := suffixGen(t, "querySuffix")
		queryID := varyCase(t, queryBase, "queryCase") + querySuffix

		agent := rapid.SampledFrom([]string{"claude", "codex"}).Draw(t, "agent")
		api := rapid.SampledFrom([]string{"messages", "chat", "responses"}).Draw(t, "api")
		disable1M := rapid.Bool().Draw(t, "disable1M")

		l := StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:                    "prop-gw",
				Kind:                    "launcher",
				Agent:                   agent,
				API:                     api,
				BaseURL:                 "https://gateway.example.com",
				DisableOneMillionSuffix: disable1M,
			},
			GatewayCatalog: gatewayCatalogForTest(catID),
		}

		_, unlisted := UnlistedGatewayModel(l, queryID)
		_, matched := gatewayCatalogMatchedModel(l, queryID)
		_, reconciledUnlisted := reconcileGatewayCatalog(l, []string{queryID})
		inReconciledUnlisted := slices.Contains(reconciledUnlisted, queryID)

		if unlisted == matched {
			t.Fatalf("UnlistedGatewayModel=%v disagrees with gatewayCatalogMatchedModel=%v for cat=%q query=%q (messages=%v disable1M=%v)",
				unlisted, matched, catID, queryID, l.MessagesBase(), disable1M)
		}
		if unlisted != inReconciledUnlisted {
			t.Fatalf("UnlistedGatewayModel=%v disagrees with reconcileGatewayCatalog unlisted=%v for cat=%q query=%q",
				unlisted, reconciledUnlisted, catID, queryID)
		}

		baseEqual := strings.EqualFold(catBase, queryBase)
		exactFold := strings.EqualFold(catID, queryID)
		wantListed := exactFold || (baseEqual && l.MessagesBase() && !disable1M)
		if unlisted == wantListed {
			t.Fatalf("cat=%q query=%q messages=%v disable1M=%v: unlisted=%v, want unlisted=%v",
				catID, queryID, l.MessagesBase(), disable1M, unlisted, !wantListed)
		}
	})
}
