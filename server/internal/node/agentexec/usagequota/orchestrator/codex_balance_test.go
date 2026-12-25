package orchestrator_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexBalanceOnly(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		raw, amount string
		spendable   bool
	}{
		{`"12.3400"`, "12.3400", true},
		{`0.00001`, "0.00001", true},
		{`"0"`, "0", false},
		{`null`, "", false},
		{`-1`, "", false},
		{`"NaN"`, "", false},
		{`"not a number"`, "", false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			raw := fmt.Sprintf(`{"rateLimits":{"planType":"ent26","credits":{"hasCredits":true,"balance":%s}}}`, tc.raw)
			app, appOK := usagequota.ParseCodexAppRateLimits([]byte(raw), "workspace", nil, now)
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			line := fmt.Sprintf(`{"timestamp":"2026-01-01T00:00:00Z","payload":{"type":"token_count","rate_limits":{"plan_type":"ent26","credits":{"has_credits":true,"balance":%s}}}}`, tc.raw)
			if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			rollout, rolloutOK := orchestrator.CodexRolloutUsageAccount(path, now)
			if want := tc.amount != ""; appOK != want || rolloutOK != want {
				t.Fatalf("app=%t rollout=%t, want %t", appOK, rolloutOK, want)
			}
			if !appOK {
				return
			}
			for _, a := range []proto.UsageAccount{app.UsageAccount, rollout} {
				if a.Name != "Codex Enterprise" || a.Windows == nil || len(a.Windows) != 0 || a.Balance == nil ||
					a.Balance.Amount != tc.amount || a.Balance.Currency != "Credits" || a.CreditsAvailable != tc.spendable {
					t.Errorf("unexpected reading: %+v, balance %+v", a, a.Balance)
				}
			}
		})
	}
}

func TestCodexBalanceDoesNotOverrideSubscriptionOrSpendingPolicy(t *testing.T) {
	now := time.Now()
	parse := func(fields string) (proto.UsageNodeAccount, bool) {
		return usagequota.ParseCodexAppRateLimits([]byte(`{"rateLimits":{`+fields+`}}`), "workspace", nil, now)
	}
	const credits = `"credits":{"hasCredits":true,"balance":"10"}`
	if a, ok := parse(credits + `,"primary":{"usedPercent":60,"windowDurationMins":300}`); !ok || a.Balance != nil || !a.CreditsAvailable || len(a.Windows) != 1 {
		t.Errorf("windowed: %+v", a)
	}
	if a, ok := parse(credits + `,"spendControlReached":true`); !ok || a.Balance == nil || a.CreditsAvailable {
		t.Errorf("spending disabled: %+v", a)
	}
	for _, fields := range []string{
		`"credits":{"hasCredits":false,"balance":"10"}`,
		`"credits":{"hasCredits":true,"unlimited":true,"balance":"0"}`,
		`"credits":{"hasCredits":true}`,
		credits + `,"primary":{"usedPercent":20}`,
	} {
		if _, ok := parse(fields); ok {
			t.Errorf("unexpected balance for %s", fields)
		}
	}
}
