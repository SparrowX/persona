package usagequota_test

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated pure quota-scope tests from internal/node/quota_scope_test.go (W13-2A, Refs #41307 / #33387).
func TestLauncherQuotaScopesUseConfiguredAccountInstances(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	aliasOfFirst := filepath.Join(dir, "one-link")
	resolve := func(p string) string {
		if p == aliasOfFirst {
			return first
		}
		return p
	}
	rows := usagequota.LauncherQuotaScopes([]proto.Launcher{
		{Name: "claude-first", ConfigDir: first},
		{Name: "claude-same", ConfigDir: first},
		{Name: "claude-symlink", ConfigDir: aliasOfFirst},
		{Name: "claude-second", ConfigDir: second},
		{Name: "unknown"},
		{Name: "relative", ConfigDir: "relative/dir"},
		{Name: "with-agent", Agent: "codex", ConfigDir: first},
		{Name: "with-baseurl", BaseURL: "https://gw.example.com", ConfigDir: first},
		{Name: "pre-scoped", ConfigDir: first, QuotaScope: "custom:scope"},
	}, resolve)
	if rows[0].QuotaScope == "" || rows[0].QuotaScope != rows[1].QuotaScope ||
		rows[0].QuotaScope != rows[2].QuotaScope ||
		rows[0].QuotaScope == rows[3].QuotaScope ||
		rows[4].QuotaScope != "" || rows[5].QuotaScope != "" ||
		rows[6].QuotaScope != "" || rows[7].QuotaScope != "" ||
		rows[8].QuotaScope != "custom:scope" {
		t.Fatalf("Claude accounts: %+v", rows)
	}
	if rows[0].QuotaScope != usagequota.ProfileScopeKey("claude", first) {
		t.Fatalf("Claude scope = %q, want %q", rows[0].QuotaScope, usagequota.ProfileScopeKey("claude", first))
	}
	if proto.RuntimeQuotaScope("runtime-a", "same-launcher") == proto.RuntimeQuotaScope("runtime-b", "same-launcher") {
		t.Fatal("two registered runtime instances share a quota scope")
	}
}
