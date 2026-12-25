package orchestrator_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated from internal/node/usagewindows_persist_test.go (W13-2A, Refs #41307 / #33387).
func TestStoreRestoreFiltersSampleTimes(t *testing.T) {
	st := orchestrator.NewStore(t.TempDir())
	now := time.Now().UTC()
	accounts := map[string]proto.UsageNodeAccount{}
	for source, at := range map[string]time.Time{
		"fresh": now.Add(-time.Minute),
		"old":   now.Add(-orchestrator.MaxAge - time.Second),
		"ahead": now.Add(5*time.Minute + time.Second),
		"zero":  {},
	} {
		accounts[source] = proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{SampledAt: at}, SourceKey: source}
	}
	if err := st.Write(accounts); err != nil {
		t.Fatal(err)
	}
	res := st.Restore(now)
	if !res.Usable || res.Count != 4 || res.Removed != 3 {
		t.Fatalf("unexpected restore counts: %+v", res)
	}
	if len(res.Accounts) != 1 || res.Accounts["fresh"].SourceKey != "fresh" {
		t.Fatalf("want only the fresh sample, got %+v", res.Accounts)
	}
}

func TestStoreRestoreHandlesUnreadableCache(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, data string
	}{
		{name: "missing"},
		{name: "empty"},
		{name: "corrupt", data: `{"runtime:agy":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := orchestrator.NewStore(t.TempDir())
			if tc.name != "missing" {
				if err := os.MkdirAll(filepath.Dir(st.Path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(st.Path, []byte(tc.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res := st.Restore(now)
			if res.Usable || len(res.Accounts) != 0 {
				t.Fatalf("want unusable empty restore for %s, got %+v", tc.name, res)
			}
		})
	}
}

// Migrated from internal/node/usagewindows_claude_test.go (W13-2A, Refs #41307 / #33387).
func TestStoreRestoreSanitizesContaminatedClaudeDetails(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	r5 := now.Add(2 * time.Hour)
	st := orchestrator.NewStore(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(st.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 22, ResetsAt: &r5}},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com"},
		},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	res := st.Restore(now)
	if !res.Usable || !res.Sanitized {
		t.Fatalf("expected restore to mark contaminated details sanitized: %+v", res)
	}
	restored := res.Accounts["claude:claude-a.json"]
	if restored.Plan != "" || restored.Name != "Claude" || restored.Details == nil || restored.Details.Email != "other@example.com" {
		t.Fatalf("restored named seat was not sanitized: %+v", restored)
	}
}
