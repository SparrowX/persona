package usagequota

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestParseAgyUsageQuotaMigrated is the exact white-box case moved from the
// node root's usagewindows_agy_test.go (#33387, W10-1b1). The wire parser
// core lives in node/agentexec/agy/quota; this pins the window mapping the node
// quota cluster relies on.
func TestParseAgyUsageQuota(t *testing.T) {
	now := time.Date(2026, 11, 20, 23, 0, 0, 0, time.UTC)
	fiveHourReset := now.Add(5 * time.Hour)
	weeklyReset := now.Add(7 * 24 * time.Hour)
	got := quota.ParseQuotaWindows([]byte(`{"response":{
		"buckets":[
			{"bucketId":"a-weekly","window":"604800s","remainingFraction":0.25,"resetTime":"2026-11-27T23:00:00Z"},
			{"bucketId":"a-5h","remainingFraction":1.2},
			{"bucketId":"b_weekly","remainingFraction":-0.2,"modelId":"Other"},
			{"window":"5h","remainingFraction":0.4,"modelId":"Expired","resetTime":"2026-11-20T23:00:00Z"},
			{"window":"5h","remainingFraction":0.4,"modelId":"Disabled","disabled":true},
			{"window":"5h","remainingAmount":12,"modelId":"Amount"},
			{"window":"monthly","remainingFraction":0.1},
			{"window":"5h","remainingFraction":0.5,"modelId":"Example Flash"}
		],
		"groups":[{"displayName":"Example Models","buckets":[
			{"window":"18000s","remainingFraction":0.75,"resetTime":"2026-11-21T04:00:00Z"},
			{"window":"5h","remainingFraction":0.25,"modelId":"Example Flash"},
			{"window":" Weekly ","remainingFraction":1,"resetTime":"1970-01-01T00:00:00Z"}
		]}]
	}}`), now)
	want := []proto.UsageWindow{
		{Label: "5h", WindowMinutes: 300, UsedPercent: 0},
		{Label: "5h", WindowMinutes: 300, UsedPercent: 50, Model: "Example Flash"},
		{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &fiveHourReset, Model: "Example Models"},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 75, ResetsAt: &weeklyReset},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 100, Model: "Other"},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 0, Model: "Example Models"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("quota windows = %+v, want %+v", got, want)
	}
	for _, payload := range []string{
		`{}`, `{"response":{}}`, `{"response":{"buckets":null}}`, `{"response":{"groups":{}}}`,
		`{"response":{"groups":[{"buckets":null}],"buckets":[{"window":"5h","remainingFraction":0.5}]}}`,
	} {
		if got := quota.ParseQuotaWindows([]byte(payload), now); len(got) != 0 {
			t.Errorf("payload %s produced windows %+v", payload, got)
		}
	}
}

func TestDedupeAgyUsagePreservesMergedLaunchers(t *testing.T) {
	now := time.Now().UTC()
	sourceA := proto.AgyLauncherUsageSource("agy-acct-a")
	sourceB := proto.AgyLauncherUsageSource("agy-acct-b")
	accounts := map[string]proto.UsageNodeAccount{
		"runtime:agy:acct-a": {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: now},
			SourceKey:    "runtime:agy:acct-a",
			AccountKey:   "acct-a",
		},
		sourceA: {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: now.Add(-time.Minute)},
			SourceKey:    sourceA,
			AccountKey:   "acct-a",
			Launchers:    []string{"agy-acct-a"},
		},
		sourceB: {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: now},
			SourceKey:    sourceB,
			AccountKey:   "acct-b",
			Launchers:    []string{"agy-acct-b"},
		},
	}

	dedupeAgyUsage(accounts)
	if len(accounts) != 2 {
		t.Fatalf("expected 2 deduplicated accounts, got %+v", accounts)
	}
	if want := []string{"agy", "agy-acct-a"}; !reflect.DeepEqual(accounts["runtime:agy:acct-a"].Launchers, want) {
		t.Fatalf("runtime:agy:acct-a launchers = %v, want %v", accounts["runtime:agy:acct-a"].Launchers, want)
	}
	if want := []string{"agy-acct-b"}; !reflect.DeepEqual(accounts[sourceB].Launchers, want) {
		t.Fatalf("sourceB launchers = %v, want %v", accounts[sourceB].Launchers, want)
	}
}

func TestDedupeAgyUsageByEmail(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, runtimeKey, launcherKey, launcherName string
		want                                        int
	}{
		{name: "keyed launcher", launcherKey: "agy-a", launcherName: "alice@example.com", want: 1},
		{name: "keyed runtime", runtimeKey: "agy-a", launcherName: "alice@example.com", want: 1},
		{name: "both keyless", launcherName: "alice@example.com", want: 1},
		{name: "different keys", runtimeKey: "agy-a", launcherKey: "agy-b", launcherName: "alice@example.com", want: 2},
		{name: "different emails", launcherKey: "agy-b", launcherName: "bob@example.com", want: 2},
		{name: "ambiguous email", runtimeKey: "agy-a", launcherKey: "agy-b", launcherName: "alice@example.com", want: 3},
		{name: "unnamed", launcherName: "Antigravity", want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtimeName := " Alice@Example.COM "
			if tc.launcherName == "Antigravity" {
				runtimeName = tc.launcherName
			}
			accounts := map[string]proto.UsageNodeAccount{
				"runtime:agy":    {UsageAccount: proto.UsageAccount{Provider: "agy", Name: runtimeName, SampledAt: now}, AccountKey: tc.runtimeKey},
				"agy-launcher:a": {UsageAccount: proto.UsageAccount{Provider: "antigravity", Name: tc.launcherName, SampledAt: now.Add(-time.Minute)}, AccountKey: tc.launcherKey},
			}
			if tc.name == "ambiguous email" {
				accounts["agy-launcher:b"] = proto.UsageNodeAccount{
					UsageAccount: proto.UsageAccount{Provider: "agy", Name: "alice@example.com", SampledAt: now},
				}
			}
			dedupeAgyUsage(accounts)
			if len(accounts) != tc.want {
				t.Fatalf("expected %d accounts, got %+v", tc.want, accounts)
			}
			if tc.want == 1 {
				wantKey := tc.runtimeKey + tc.launcherKey
				if got := accounts["runtime:agy"]; !got.SampledAt.Equal(now) || got.AccountKey != wantKey {
					t.Fatalf("expected the latest reading with key %q, got %+v", wantKey, got)
				}
			}
		})
	}
}

func TestIsAgyWrapperLauncherAndBackfillLaunchers(t *testing.T) {
	for _, tc := range []struct {
		name string
		l    proto.Launcher
		want bool
	}{
		{name: "path wrapper", l: proto.Launcher{Name: "agy-work", Agent: AgyAgent, Source: "path"}, want: true},
		{name: "zshrc wrapper", l: proto.Launcher{Name: "agy-alt", Agent: AgyAgent, Source: "zshrc"}, want: true},
		{name: "plain agy excluded", l: proto.Launcher{Name: "agy", Agent: AgyAgent, Source: "path"}, want: false},
		{name: "remote excluded", l: proto.Launcher{Name: "agy-remote", Agent: AgyAgent, Source: "path", RemoteAgent: true}, want: false},
		{name: "managed excluded", l: proto.Launcher{Name: "agy-managed", Agent: AgyAgent, Source: "managed"}, want: false},
		{name: "other agent excluded", l: proto.Launcher{Name: "claude-work", Agent: "claude", Source: "path"}, want: false},
	} {
		if got := IsAgyWrapperLauncher(tc.l); got != tc.want {
			t.Errorf("%s: IsAgyWrapperLauncher = %v, want %v", tc.name, got, tc.want)
		}
	}

	sourceB := proto.AgyLauncherUsageSource("agy-acct-b")
	view := map[string]proto.UsageNodeAccount{
		sourceB: {
			UsageAccount: proto.UsageAccount{Provider: "antigravity"},
			SourceKey:    sourceB,
			AccountKey:   "acct-b",
		},
	}
	cachedCalls := 0
	BackfillAgyWrapperLaunchers(view, func() []proto.Launcher {
		cachedCalls++
		return []proto.Launcher{
			{Name: "agy", Agent: AgyAgent, Source: "path"},
			{Name: "agy-acct-b", Agent: AgyAgent, Source: "path"},
		}
	})
	if cachedCalls != 1 || !reflect.DeepEqual(view[sourceB].Launchers, []string{"agy-acct-b"}) {
		t.Fatalf("backfill calls=%d launchers=%+v", cachedCalls, view[sourceB].Launchers)
	}
	// When all entries already have launchers, cachedLaunchers must not be called.
	BackfillAgyWrapperLaunchers(view, func() []proto.Launcher {
		cachedCalls++
		return nil
	})
	if cachedCalls != 1 {
		t.Fatalf("expected cachedLaunchers to be skipped when already populated, got %d calls", cachedCalls)
	}
}

func TestCollidingAgyWrapperTargetsRules(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	reset5hA := now.Add(3 * time.Hour).Add(100 * time.Millisecond)
	reset5hB := now.Add(3 * time.Hour).Add(900 * time.Millisecond) // same second as reset5hA
	resetDiff := now.Add(3*time.Hour + time.Second)                // differs by 1 second
	srcA := proto.AgyLauncherUsageSource("agy-a")
	srcB := proto.AgyLauncherUsageSource("agy-b")
	wrappers := map[string]string{srcA: "agy-a", srcB: "agy-b"}

	t.Run("distinct keys sharing same-second timed reset collide in deterministic order", func(t *testing.T) {
		found := map[string]proto.UsageNodeAccount{
			srcB: {
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, ResetsAt: &reset5hB, Model: "Gemini Models"}}},
				AccountKey:   "key-b",
			},
			srcA: {
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, ResetsAt: &reset5hA, Model: "Gemini Models"}}},
				AccountKey:   "key-a",
			},
		}
		got := CollidingAgyWrapperTargets(nil, found, wrappers, nil, now)
		if want := []string{srcA, srcB}; !reflect.DeepEqual(got, want) {
			t.Fatalf("colliding = %v, want %v", got, want)
		}
	})

	t.Run("open windows without ResetsAt and 1s-different resets do not collide", func(t *testing.T) {
		openFound := map[string]proto.UsageNodeAccount{
			srcA: {UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, Model: "Gemini Models"}}}, AccountKey: "key-a"},
			srcB: {UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, Model: "Gemini Models"}}}, AccountKey: "key-b"},
		}
		if got := CollidingAgyWrapperTargets(nil, openFound, wrappers, nil, now); len(got) != 0 {
			t.Fatalf("open windows collided: %v", got)
		}
		diffFound := map[string]proto.UsageNodeAccount{
			srcA: {UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, ResetsAt: &reset5hA, Model: "Gemini Models"}}}, AccountKey: "key-a"},
			srcB: {UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, ResetsAt: &resetDiff, Model: "Gemini Models"}}}, AccountKey: "key-b"},
		}
		if got := CollidingAgyWrapperTargets(nil, diffFound, wrappers, nil, now); len(got) != 0 {
			t.Fatalf("different reset seconds collided: %v", got)
		}
	})

	t.Run("wrapper colliding with existing runtime entry returns only the non-failed wrapper", func(t *testing.T) {
		existing := map[string]proto.UsageNodeAccount{
			"runtime:agy:key-b": {
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now.Add(-time.Minute), Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, ResetsAt: &reset5hA, Model: "Gemini Models"}}},
				AccountKey:   "key-b",
			},
		}
		found := map[string]proto.UsageNodeAccount{
			srcA: {
				UsageAccount: proto.UsageAccount{Provider: AgyAgent, SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, ResetsAt: &reset5hB, Model: "Gemini Models"}}},
				AccountKey:   "key-a",
			},
		}
		if got := CollidingAgyWrapperTargets(existing, found, wrappers, nil, now); !reflect.DeepEqual(got, []string{srcA}) {
			t.Fatalf("runtime collision = %v, want [%s]", got, srcA)
		}
		if got := CollidingAgyWrapperTargets(existing, found, wrappers, map[string]bool{srcA: true}, now); len(got) != 0 {
			t.Fatalf("failed source was returned: %v", got)
		}
	})
}
