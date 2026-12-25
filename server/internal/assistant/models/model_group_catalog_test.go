package models

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// groupCatalogService builds a models component with the supplied managed launchers persisted, mirroring the
// background group edit fixtures.
func groupCatalogService(t *testing.T, launchers ...StoredLauncher) *Component {
	t.Helper()
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newMemStoreL3())
	putLaunchers(t, s, launchers...)
	return s
}

func groupProviderModelIDs(t *testing.T, raw, providerID string) []string {
	t.Helper()
	var out struct {
		Providers []struct {
			ID     string                `json:"id"`
			Models []proto.ProviderModel `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("ModelGroupSetting payload is not JSON: %v\n%s", err, raw)
	}
	for _, p := range out.Providers {
		if p.ID != providerID {
			continue
		}
		ids := make([]string, 0, len(p.Models))
		for _, m := range p.Models {
			ids = append(ids, m.ID)
		}
		return ids
	}
	t.Fatalf("provider %s missing from group payload: %s", providerID, raw)
	return nil
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func countID(ids []string, want string) int {
	n := 0
	for _, id := range ids {
		if id == want {
			n++
		}
	}
	return n
}

// TestModelGroupSettingMergesReadySyncedCatalog verifies that a ready gateway catalog contributes its compatible
// chat models to the model_config.kb candidate list, de-duplicated against the durable checked selection, while
// non-chat catalog entries stay out.
func TestModelGroupSettingMergesReadySyncedCatalog(t *testing.T) {
	ready := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name:    "kb-gw",
		Kind:    "api",
		API:     "messages",
		BaseURL: "https://kb-gw.example.com",
		Model:   "static-default",
		Models:  []proto.ProviderModel{{ID: "static-pick"}, {ID: "shared-model"}},
	}, GatewayCatalog: &gatewayModelCatalog{SyncedAt: time.Now().UTC(), Models: []proto.ProviderModel{
		{ID: "shared-model"},
		{ID: "synced-only-model"},
		{ID: "vendor/new-chat-model"},
		{ID: "text-embedding-3-small"},
	}}}
	s := groupCatalogService(t, ready)

	raw, err := s.ModelGroupSetting(context.Background(), "kb")
	if err != nil {
		t.Fatalf("ModelGroupSetting(kb): %v", err)
	}
	ids := groupProviderModelIDs(t, raw, "launcher.kb-gw")

	for _, want := range []string{"static-pick", "shared-model", "synced-only-model", "vendor/new-chat-model"} {
		if !containsID(ids, want) {
			t.Fatalf("ready catalog model %q missing from kb candidates %v", want, ids)
		}
	}
	if countID(ids, "shared-model") != 1 {
		t.Fatalf("shared model must be de-duplicated to one row, got %v", ids)
	}
	if containsID(ids, "text-embedding-3-small") {
		t.Fatalf("non-chat catalog model must not be offered, got %v", ids)
	}
}

// TestModelGroupSettingFallsBackWithoutReadyCatalog verifies that a launcher which never synced (or whose sync
// failed with no catalog) keeps exactly its durable advertised models and is not polluted by catalog merging.
func TestModelGroupSettingFallsBackWithoutReadyCatalog(t *testing.T) {
	unsynced := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "plain-gw", Kind: "api", API: "messages",
		Model:  "plain-default",
		Models: []proto.ProviderModel{{ID: "plain-static"}},
	}}
	emptyCatalog := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "empty-cat-gw", Kind: "api", API: "chat",
		Model:  "empty-default",
		Models: []proto.ProviderModel{{ID: "empty-static"}},
	}, GatewayCatalog: &gatewayModelCatalog{SyncedAt: time.Now().UTC()}}
	zeroTimeCatalog := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "zero-cat-gw", Kind: "api", API: "chat",
		Model:  "zero-default",
		Models: []proto.ProviderModel{{ID: "zero-static"}},
	}, GatewayCatalog: &gatewayModelCatalog{Models: []proto.ProviderModel{{ID: "never-synced"}}}}
	s := groupCatalogService(t, unsynced, emptyCatalog, zeroTimeCatalog)

	raw, err := s.ModelGroupSetting(context.Background(), "kb")
	if err != nil {
		t.Fatalf("ModelGroupSetting(kb): %v", err)
	}
	if got := groupProviderModelIDs(t, raw, "launcher.plain-gw"); len(got) != 1 || got[0] != "plain-static" {
		t.Fatalf("unsynced launcher candidates = %v, want only plain-static", got)
	}
	if got := groupProviderModelIDs(t, raw, "launcher.empty-cat-gw"); len(got) != 1 || got[0] != "empty-static" {
		t.Fatalf("empty catalog candidates = %v, want only empty-static", got)
	}
	if got := groupProviderModelIDs(t, raw, "launcher.zero-cat-gw"); len(got) != 1 || got[0] != "zero-static" {
		t.Fatalf("zero-time catalog candidates = %v, want only zero-static", got)
	}
}

// TestPrepareGroupSettingAcceptsSyncedCatalogModel verifies the write side accepts a model that exists only in the
// ready synced catalog: the same merged candidate universe backs the strict persona_settings validation.
func TestPrepareGroupSettingAcceptsSyncedCatalogModel(t *testing.T) {
	ready := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name:    "kb-gw",
		Kind:    "api",
		API:     "messages",
		BaseURL: "https://kb-gw.example.com",
		Model:   "static-default",
		Models:  []proto.ProviderModel{{ID: "static-pick"}},
	}, GatewayCatalog: &gatewayModelCatalog{SyncedAt: time.Now().UTC(), Models: []proto.ProviderModel{
		{ID: "synced-only-model"},
	}}}
	s := groupCatalogService(t, ready)

	prep, unchanged, err := s.PrepareGroupSetting(context.Background(), "kb",
		json.RawMessage(`{"provider":"launcher.kb-gw","model":"synced-only-model"}`))
	if err != nil {
		t.Fatalf("synced catalog model rejected by strict group validation: %v", err)
	}
	if unchanged != "" {
		t.Fatalf("real catalog model edit reported unchanged: %q", unchanged)
	}
	if got := prep.Binding(); got.Provider != "launcher.kb-gw" || got.Model != "synced-only-model" {
		t.Fatalf("prepared binding = %+v", got)
	}

	// A model absent from both the checked set and the catalog still fails closed and names choices.
	if _, _, err := s.PrepareGroupSetting(context.Background(), "kb",
		json.RawMessage(`{"provider":"launcher.kb-gw","model":"ghost-model"}`)); err == nil {
		t.Fatal("model outside the advertised and synced universe must be rejected")
	}
}

// TestModelGroupSettingPassthroughCatalogStaysRecommendationOnly covers a managed gateway whose durable model
// selection is empty. Empty selection means passthrough: the ready synced catalog is visible as recommendations in
// the GET candidates, but strict settings validation must not turn it into a hard allow-list, so a custom model the
// gateway serves yet /v1/models omits can still be saved.
func TestModelGroupSettingPassthroughCatalogStaysRecommendationOnly(t *testing.T) {
	passthrough := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name:    "passthrough-gw",
		Kind:    "api",
		API:     "messages",
		BaseURL: "https://passthrough.example.com",
		Model:   "gateway-default",
		// Models intentionally empty: no durable checked selection, so the gateway passes any id through.
	}, GatewayCatalog: &gatewayModelCatalog{SyncedAt: time.Now().UTC(), Models: []proto.ProviderModel{
		{ID: "synced-recommended"},
		{ID: "vendor/listed-model"},
	}}}
	s := groupCatalogService(t, passthrough)
	ctx := context.Background()

	raw, err := s.ModelGroupSetting(ctx, "kb")
	if err != nil {
		t.Fatalf("ModelGroupSetting(kb): %v", err)
	}
	ids := groupProviderModelIDs(t, raw, "launcher.passthrough-gw")
	if !containsID(ids, "synced-recommended") || !containsID(ids, "vendor/listed-model") {
		t.Fatalf("passthrough GET candidates must still show synced recommendations, got %v", ids)
	}

	// A custom id absent from the synced catalog must be accepted by strict validation (passthrough).
	prep, unchanged, err := s.PrepareGroupSetting(ctx, "kb",
		json.RawMessage(`{"provider":"launcher.passthrough-gw","model":"custom-model-not-discovered"}`))
	if err != nil {
		t.Fatalf("passthrough custom model must not be blocked by the recommendation catalog: %v", err)
	}
	if unchanged != "" {
		t.Fatalf("custom passthrough edit reported unchanged: %q", unchanged)
	}
	if got := prep.Binding(); got.Provider != "launcher.passthrough-gw" || got.Model != "custom-model-not-discovered" {
		t.Fatalf("prepared binding = %+v", got)
	}

	// A catalog-recommended id is accepted as well.
	if _, _, err := s.PrepareGroupSetting(ctx, "kb",
		json.RawMessage(`{"provider":"launcher.passthrough-gw","model":"synced-recommended"}`)); err != nil {
		t.Fatalf("synced recommendation model rejected for passthrough gateway: %v", err)
	}
}

// TestModelGroupSettingNonEmptySelectionStillEnforcesUnionAllowList verifies that a gateway with a durable checked
// selection keeps strict validation over the checked set plus the ready synced catalog; an unknown id is refused.
func TestModelGroupSettingNonEmptySelectionStillEnforcesUnionAllowList(t *testing.T) {
	selected := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name:    "selected-gw",
		Kind:    "api",
		API:     "messages",
		BaseURL: "https://selected.example.com",
		Model:   "checked-default",
		Models:  []proto.ProviderModel{{ID: "checked-model"}},
	}, GatewayCatalog: &gatewayModelCatalog{SyncedAt: time.Now().UTC(), Models: []proto.ProviderModel{
		{ID: "synced-model"},
	}}}
	s := groupCatalogService(t, selected)

	if _, _, err := s.PrepareGroupSetting(context.Background(), "kb",
		json.RawMessage(`{"provider":"launcher.selected-gw","model":"synced-model"}`)); err != nil {
		t.Fatalf("catalog model should be admitted for a non-empty selection: %v", err)
	}
	if _, _, err := s.PrepareGroupSetting(context.Background(), "kb",
		json.RawMessage(`{"provider":"launcher.selected-gw","model":"custom-undiscovered"}`)); err == nil {
		t.Fatal("non-empty selection must keep rejecting an id outside checked and synced rows")
	}
}

// TestMergeProviderModelUniverseDeduplicates covers the pure union order and identity collapse.
func TestMergeProviderModelUniverseDeduplicates(t *testing.T) {
	selected := []proto.ProviderModel{{ID: "a"}, {ID: "b"}}
	catalog := []proto.ProviderModel{{ID: "b"}, {ID: "c"}, {ID: ""}}
	got := mergeProviderModelUniverse(selected, catalog)
	ids := make([]string, 0, len(got))
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	want := []string{"a", "b", "c"}
	if len(ids) != len(want) {
		t.Fatalf("merged ids = %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("merged ids = %v, want order %v", ids, want)
		}
	}
}
