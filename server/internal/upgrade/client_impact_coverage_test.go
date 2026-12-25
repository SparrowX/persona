package upgrade

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func coverageStore(t *testing.T, tokens []db.DeviceToken, apps map[string]assistantwire.ClientApp) *fakeClientStore {
	t.Helper()
	return &fakeClientStore{
		tokens:   tokens,
		settings: map[string]any{ClientAppsSetting: apps},
	}
}

func TestClientImpactCoverageDistinguishesAffectedAndRecoverable(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := coverageStore(t,
		[]db.DeviceToken{{ID: "old-phone", Name: "Old Phone"}, {ID: "new-phone", Name: "New Phone"}},
		map[string]assistantwire.ClientApp{
			// Protocol 1 is below the candidate floor 2: known affected and app-update recoverable.
			"old-phone": {Platform: "ios", Version: "1.0", Build: "100", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now.Add(-time.Hour)},
			// Protocol 2 meets the floor: observed manageable but not rejected.
			"new-phone": {Platform: "ios", Version: "2.0", Build: "200", ClientProtocol: 2, MinHubProtocol: 1, SeenAt: now.Add(-time.Minute)},
		})
	got, err := CollectClientPreflight(context.Background(), store, policyForTest(t), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Coverage()
	if c.KnownAffected() != 1 || c.Recoverable() != 1 || c.ServerMismatch() != 0 {
		t.Fatalf("coverage = %+v, want 1 affected/recoverable", c)
	}
	if c.ManageableObserved() != 2 || c.ManageableRejected() != 1 {
		t.Fatalf("manageable counts = observed %d rejected %d, want 2/1", c.ManageableObserved(), c.ManageableRejected())
	}
	if c.LastEntryLockout() {
		t.Fatal("one compatible entry remains, so lockout must not be flagged")
	}
	if len(c.Surfaces()) != len(DefaultUnobservedSurfaces()) {
		t.Fatalf("surfaces = %d, want the default blind-spot list", len(c.Surfaces()))
	}
}

func TestClientImpactCoverageFlagsLastEntryLockout(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := coverageStore(t,
		[]db.DeviceToken{{ID: "last-phone", Name: "Last Phone"}},
		map[string]assistantwire.ClientApp{
			"last-phone": {Platform: "android", Version: "1.0", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
		})
	got, err := CollectClientPreflight(context.Background(), store, policyForTest(t), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastEntryLockout() || !got.Coverage().LastEntryLockout() {
		t.Fatalf("single observed manageable device rejected: coverage=%+v", got.Coverage())
	}
	// The lockout guidance must name reachable recovery entries in both English and Chinese.
	en := got.Render(i18n.En)
	for _, want := range []string{
		"last management", "bundled web interface", "personad upgrade check",
		"--allow-client-incompat", "previous Hub program",
		"Not observed by this inventory", "CLI and automation", "Extensions are checked",
	} {
		if !strings.Contains(en, want) {
			t.Errorf("English report missing %q:\n%s", want, en)
		}
	}
	zh := got.Render(i18n.ZhHans)
	for _, want := range []string{"锁死最后一个管理入口", "Web 界面", "personad upgrade check", "此前版本的 Hub 程序"} {
		if !strings.Contains(zh, want) {
			t.Errorf("Chinese report missing %q:\n%s", want, zh)
		}
	}
}

func TestClientImpactCoverageCountsUnobservedCredentialsAndServerMismatch(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := coverageStore(t,
		[]db.DeviceToken{
			{ID: "mismatch", Name: "Newer Client"},
			{ID: "silent", Name: "Silent Device"},
		},
		map[string]assistantwire.ClientApp{
			// Client requires hub protocol 9 while this candidate speaks 1: HubTooOld, not app-recoverable.
			"mismatch": {Platform: "ios", Version: "9.0", Build: "900", ClientProtocol: 3, MinHubProtocol: 9, SeenAt: now},
		})
	got, err := CollectClientPreflight(context.Background(), store, policyForTest(t), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Coverage()
	if c.ServerMismatch() != 1 || c.Recoverable() != 0 {
		t.Fatalf("coverage = %+v, want one server mismatch", c)
	}
	// "silent" is a valid credential with no fresh report: an unobserved manageable entry, not a safe one.
	if c.UnobservedManageable() != 1 {
		t.Fatalf("UnobservedManageable = %d, want 1", c.UnobservedManageable())
	}
	if c.ManageableObserved() != 1 || c.ManageableRejected() != 1 || !c.LastEntryLockout() {
		t.Fatalf("lockout accounting = %+v, want the one observed entry rejected", c)
	}
	out := got.Render(i18n.En)
	if !strings.Contains(out, "no fresh report") {
		t.Errorf("report must call out the unobserved credential:\n%s", out)
	}
}

func TestClientImpactCoverageEmptyInventoryHasNoLockoutAndRendersNothing(t *testing.T) {
	got, err := CollectClientPreflight(context.Background(),
		&fakeClientStore{tokens: []db.DeviceToken{{ID: "a", Name: "A"}}}, policyForTest(t), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.Blocking() || got.LastEntryLockout() {
		t.Fatalf("empty inventory must not block or lock out: %+v", got.Coverage())
	}
	// A known registered credential without any report is still an unobserved manageable entry.
	if got.Coverage().UnobservedManageable() != 1 {
		t.Fatalf("UnobservedManageable = %d, want 1", got.Coverage().UnobservedManageable())
	}
	if got.Render(i18n.En) != "" {
		t.Fatal("non-blocking report must render empty")
	}
}
