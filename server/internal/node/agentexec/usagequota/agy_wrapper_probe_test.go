package usagequota

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProbeAgyWrapperUsagePrefersCLIWithCachedIdentity(t *testing.T) {
	mem := NewAgyWrapperMemory()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}
	identity := AgyIdentity{Name: "a@example.com", Plan: "Google AI Ultra", AccountKey: AgyAccountKey("a@example.com")}

	var calls []string
	cliResult, acpWorks, statusWorks := quota.CLIStatusRead, true, true
	cliProbe := func(context.Context, string) (proto.UsageNodeAccount, int) {
		calls = append(calls, "cli")
		if cliResult != quota.CLIStatusRead {
			return proto.UsageNodeAccount{}, cliResult
		}
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: AgyAgent, Name: "Antigravity", SampledAt: now, Windows: window}}, cliResult
	}
	acpProbe := func(context.Context) (proto.UsageNodeAccount, AgyIdentity, bool) {
		calls = append(calls, "acp")
		if !acpWorks {
			return proto.UsageNodeAccount{}, AgyIdentity{}, false
		}
		account := proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: AgyAgent, Name: "Antigravity", SampledAt: now, Windows: window}}
		if !statusWorks {
			return account, AgyIdentity{}, false
		}
		account.Name, account.Plan, account.AccountKey = identity.Plan, identity.Plan, identity.AccountKey
		account.AccountLabel = identity.Name
		return account, identity, true
	}
	stateKey := "agy-a\x00/bin/agy-a"
	source := proto.AgyLauncherUsageSource("agy-a")
	var kept map[string]proto.UsageNodeAccount
	round := func(name string, wantCalls string, wantName string) {
		t.Helper()
		calls = nil
		account := mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if got := strings.Join(calls, ","); got != wantCalls {
			t.Errorf("%s: calls %q, want %q", name, got, wantCalls)
		}
		if wantName == "" {
			if len(account.Windows) != 0 {
				t.Errorf("%s: got windows %+v", name, account)
			}
			return
		}
		kept = MergeUsage(kept, map[string]proto.UsageNodeAccount{source: account}, now)
		if got := kept[source]; got.AccountKey != account.AccountKey || got.AccountLabel != account.AccountLabel || got.Plan != account.Plan || !got.SampledAt.Equal(now) {
			t.Errorf("%s: merged reading changed identity or time: %+v", name, got)
		}
		wantLabel, wantTitle := wantName, account.Plan
		if wantName == "Antigravity" {
			wantLabel, wantTitle = "", "Antigravity"
		}
		if len(account.Windows) != 1 || account.AccountLabel != wantLabel || account.Name != wantTitle {
			t.Errorf("%s: account %+v, want name %q", name, account, wantName)
		}
		if wantName == identity.Name && (account.AccountKey != identity.AccountKey || account.Plan != identity.Plan) {
			t.Errorf("%s: identity not kept: %+v", name, account)
		}
		if wantName == "Antigravity" && (account.AccountKey != "" || account.Plan != "") {
			t.Errorf("%s: anonymous reading carries an identity: %+v", name, account)
		}
	}

	round("first read learns the account through ACP", "acp", identity.Name)
	round("next read uses the subcommand with the cached account", "cli", identity.Name)
	now = now.Add(agyWrapperIdentityTTL - time.Minute)
	round("still fresh", "cli", identity.Name)
	now = now.Add(2 * time.Minute)
	round("a due account is re-read through ACP", "acp", identity.Name)

	cliResult = quota.CLIStatusFailed
	round("a failed subcommand falls back to ACP the same round", "cli,acp", identity.Name)
	round("a failed subcommand is not remembered as unsupported", "cli,acp", identity.Name)

	cliResult = quota.CLIStatusUnsupported
	round("an old agy falls back to ACP", "cli,acp", identity.Name)
	round("an old agy is not asked again", "acp", identity.Name)
	now = now.Add(AgyUsageCLIRetry)
	cliResult = quota.CLIStatusRead
	round("after a day the account is due first", "acp", identity.Name)
	round("and the subcommand is tried again", "cli", identity.Name)

	// Anonymous readings after expiry cannot renew the last confirmed identity.
	now = now.Add(agyWrapperIdentityTTL + time.Minute)
	statusWorks = false
	round("ACP quota without an account", "acp", "Antigravity")
	now = now.Add(time.Minute)
	round("anonymous subcommand reads until the retry", "cli", "Antigravity")
	now = now.Add(agyWrapperIdentityRetry)
	statusWorks = true
	round("the account is read again", "acp", identity.Name)

	// A broken ACP worker on a new agy: the subcommand still reports the quota, without an account.
	mem.reset()
	now = now.Add(time.Minute)
	acpWorks = false
	round("ACP failure falls back to the subcommand", "acp,cli", "Antigravity")
	round("subcommand only until the retry", "cli", "Antigravity")

	// Both broken on an old agy: one ACP start per round after the first.
	mem.reset()
	cliResult = quota.CLIStatusUnsupported
	round("old agy with a failing ACP", "acp,cli", "")
	now = now.Add(agyWrapperIdentityRetry)
	round("old agy is not asked for the subcommand again", "acp", "")
}

func TestProbeAgyWrapperUsageInvalidatesIdentityOnEmptyOrFailure(t *testing.T) {
	stateKey := "agy-a\x00/bin/agy-a"
	idA := AgyIdentity{Name: "a@example.com", Plan: "Pro", AccountKey: AgyAccountKey("a@example.com")}
	idB := AgyIdentity{Name: "b@example.com", Plan: "Ultra", AccountKey: AgyAccountKey("b@example.com")}
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}

	t.Run("CLI empty windows invalidates cached identity for next recovery", func(t *testing.T) {
		mem := NewAgyWrapperMemory()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		nowFn := func() time.Time { return now }

		var calls []string
		cliWindows := window
		acpID := idA
		cliProbe := func(context.Context, string) (proto.UsageNodeAccount, int) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: AgyAgent, Name: "Antigravity", SampledAt: now, Windows: cliWindows,
			}}, quota.CLIStatusRead
		}
		acpProbe := func(context.Context) (proto.UsageNodeAccount, AgyIdentity, bool) {
			calls = append(calls, "acp")
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, Name: acpID.Name, Plan: acpID.Plan, SampledAt: now, Windows: window},
				AccountKey:   acpID.AccountKey,
			}, acpID, true
		}

		// Prime cached identity a@example.com via ACP.
		account := mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "acp" || account.Name != idA.Name {
			t.Fatalf("prime: calls=%v account=%+v", calls, account)
		}

		// CLI returns empty windows (e.g., signed out) -> must invalidate cached identity.
		calls = nil
		cliWindows = nil
		account = mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "cli" || len(account.Windows) != 0 {
			t.Fatalf("empty CLI: calls=%v account=%+v", calls, account)
		}

		// User signs back in as b@example.com well within the 6h TTL -> must re-verify via ACP instead of stamping a@example.com.
		calls = nil
		now = now.Add(time.Minute)
		cliWindows = window
		acpID = idB
		account = mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.Name || account.AccountKey != idB.AccountKey {
			t.Fatalf("recovery after empty CLI: calls=%v account=%+v", calls, account)
		}
	})

	t.Run("CLI failure followed by ACP failure invalidates cached identity", func(t *testing.T) {
		mem := NewAgyWrapperMemory()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		nowFn := func() time.Time { return now }

		var calls []string
		cliResult := quota.CLIStatusRead
		acpWorks := true
		acpID := idA
		cliProbe := func(context.Context, string) (proto.UsageNodeAccount, int) {
			calls = append(calls, "cli")
			if cliResult != quota.CLIStatusRead {
				return proto.UsageNodeAccount{}, cliResult
			}
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: AgyAgent, Name: "Antigravity", SampledAt: now, Windows: window,
			}}, cliResult
		}
		acpProbe := func(context.Context) (proto.UsageNodeAccount, AgyIdentity, bool) {
			calls = append(calls, "acp")
			if !acpWorks {
				return proto.UsageNodeAccount{}, AgyIdentity{}, false
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, Name: acpID.Name, Plan: acpID.Plan, SampledAt: now, Windows: window},
				AccountKey:   acpID.AccountKey,
			}, acpID, true
		}

		_ = mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		calls = nil
		cliResult = quota.CLIStatusFailed
		acpWorks = false
		account := mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "cli,acp" || len(account.Windows) != 0 {
			t.Fatalf("failed probe: calls=%v account=%+v", calls, account)
		}

		// Recovery within AgyWrapperIdentityRetry must go through ACP to confirm the new account.
		calls = nil
		now = now.Add(time.Minute)
		cliResult = quota.CLIStatusRead
		acpWorks = true
		acpID = idB
		account = mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.Name || account.AccountKey != idB.AccountKey {
			t.Fatalf("recovery after failure: calls=%v account=%+v", calls, account)
		}
	})

	t.Run("ACP failure followed by empty CLI invalidates identity rather than caching retry", func(t *testing.T) {
		mem := NewAgyWrapperMemory()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		nowFn := func() time.Time { return now }

		var calls []string
		acpWorks := false
		cliWindows := []proto.UsageWindow(nil)
		cliProbe := func(context.Context, string) (proto.UsageNodeAccount, int) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: AgyAgent, Name: "Antigravity", SampledAt: now, Windows: cliWindows,
			}}, quota.CLIStatusRead
		}
		acpProbe := func(context.Context) (proto.UsageNodeAccount, AgyIdentity, bool) {
			calls = append(calls, "acp")
			if !acpWorks {
				return proto.UsageNodeAccount{}, AgyIdentity{}, false
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, Name: idB.Name, Plan: idB.Plan, SampledAt: now, Windows: window},
				AccountKey:   idB.AccountKey,
			}, idB, true
		}

		account := mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "acp,cli" || len(account.Windows) != 0 {
			t.Fatalf("empty fallback: calls=%v account=%+v", calls, account)
		}

		calls = nil
		now = now.Add(time.Minute)
		acpWorks = true
		cliWindows = window
		account = mem.ProbeWrapper(t.Context(), stateKey, "", nowFn, cliProbe, acpProbe)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.Name || account.AccountKey != idB.AccountKey {
			t.Fatalf("recovery: calls=%v account=%+v", calls, account)
		}
	})
}
