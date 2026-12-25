package agyinput

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

const (
	outsideTestID      = "11111111-2222-4333-8444-555555555555"
	outsideOtherTestID = "22222222-3333-4444-8555-666666666666"
)

func TestAgyTerminalEnv(t *testing.T) {
	env := AgyTerminalEnv([]string{"HOME=/h"}, "abc")
	if len(env) != 2 || env[1] != ServerTokenEnv+"=abc" {
		t.Fatalf("env %v", env)
	}
	kept := []string{ServerTokenEnv + "=old", "HOME=/h"}
	if env := AgyTerminalEnv(kept, "abc"); len(env) != 2 || env[0] != ServerTokenEnv+"=old" {
		t.Fatalf("env %v", env)
	}
}

func TestAgyTerminalEnvReplacesEmptyAndWhitespaceToken(t *testing.T) {
	t.Run("empty_value_is_replaced", func(t *testing.T) {
		got := AgyTerminalEnv([]string{ServerTokenEnv + "=", "HOME=/h"}, "abc")
		want := []string{"HOME=/h", ServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("whitespace_value_is_replaced", func(t *testing.T) {
		got := AgyTerminalEnv([]string{"HOME=/h", ServerTokenEnv + "=   \t"}, "abc")
		want := []string{"HOME=/h", ServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("empty_prefix_before_valid_token_is_stripped", func(t *testing.T) {
		got := AgyTerminalEnv([]string{ServerTokenEnv + "=", ServerTokenEnv + "=old", "HOME=/h"}, "abc")
		want := []string{ServerTokenEnv + "=old", "HOME=/h"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("does_not_mutate_caller_backing_array", func(t *testing.T) {
		backing := []string{"HOME=/h", "SENTINEL=keep"}
		got := AgyTerminalEnv(backing[:1], "abc")
		want := []string{"HOME=/h", ServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if backing[1] != "SENTINEL=keep" {
			t.Fatalf("caller backing array mutated: backing[1] = %q", backing[1])
		}
	})
}

// Migrated from server/internal/node/agyoutside_test.go (#41307, W13-4E).
// Two agy processes that both claim a conversation leave it out: which one has it open cannot be told.
func TestAgyOutsideHoldersDropATwiceClaimedConversation(t *testing.T) {
	got := OutsideHolders(context.Background(), OutsideHoldersPorts{
		Agent:   "agy",
		SelfPID: 99999,
		ListProcs: func(context.Context) (map[int]OutsideProc, error) {
			return map[int]OutsideProc{1: {Cmd: "agy"}, 2: {Cmd: "agy"}, 3: {Cmd: "agy"}}, nil
		},
		ServerToken: func(context.Context, int) string { return "t" },
		PresenceOf: func(_ context.Context, pid int) string {
			if pid == 3 {
				return outsideOtherTestID
			}
			return outsideTestID
		},
		BrainOpen: func() (map[string][]int, bool) {
			return map[string][]int{}, true
		},
	})
	if _, ok := got[outsideTestID]; ok || got[outsideOtherTestID].PID != 3 {
		t.Fatalf("holders %+v", got)
	}
}

// Migrated from server/internal/node/agyoutside_test.go (#41307, W13-4E).
func TestAgyOutsideReachablePreservesCacheAndTTLOnProbeError(t *testing.T) {
	const timeout = 2 * time.Second
	newPorts := func(
		listProcs func(context.Context) (map[int]OutsideProc, error),
		brainOpen func() (map[string][]int, bool),
	) OutsideHoldersPorts {
		return OutsideHoldersPorts{
			Agent:     "agy",
			SelfPID:   99999,
			ListProcs: listProcs,
			ServerToken: func(_ context.Context, pid int) string {
				if pid == 4242 {
					return "tok-1"
				}
				return ""
			},
			PresenceOf: func(_ context.Context, pid int) string {
				if pid == 4242 {
					return outsideTestID
				}
				return outsideOtherTestID
			},
			BrainOpen: brainOpen,
		}
	}
	baseProcs := func(context.Context) (map[int]OutsideProc, error) {
		return map[int]OutsideProc{4242: {Cmd: "agy"}, 4343: {Cmd: "zsh"}, 4444: {Cmd: "agy"}}, nil
	}
	baseBrain := func() (map[string][]int, bool) {
		return map[string][]int{outsideTestID: {4242}}, true
	}

	t.Run("preserves_last_scan_on_listProcs_error", func(t *testing.T) {
		var cache OutsideCache
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		ports := newPorts(baseProcs, baseBrain)
		scan := func(ctx context.Context) map[string]OutsideHolder { return OutsideHolders(ctx, ports) }
		if !cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("not reachable after initial whole scan")
		}
		var calls int
		ports.ListProcs = func(context.Context) (map[int]OutsideProc, error) {
			calls++
			return nil, errors.New("ps failed")
		}
		cache.expire()
		if !cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("transient listProcs error wiped cached reachable holder")
		}
		if !cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("second call within TTL lost cached reachable holder")
		}
		if calls != 1 {
			t.Fatalf("listProcs calls within TTL = %d, want 1", calls)
		}
	})

	t.Run("preserves_last_scan_on_brain_probe_failure", func(t *testing.T) {
		var cache OutsideCache
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		ports := newPorts(baseProcs, baseBrain)
		scan := func(ctx context.Context) map[string]OutsideHolder { return OutsideHolders(ctx, ports) }
		if !cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("not reachable after initial whole scan")
		}
		ports.BrainOpen = func() (map[string][]int, bool) { return nil, false }
		cache.expire()
		if !cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("transient brain probe failure wiped cached reachable holder")
		}
	})

	t.Run("honors_ttl_after_cold_probe_error", func(t *testing.T) {
		var cache OutsideCache
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		var calls int
		ports := newPorts(func(context.Context) (map[int]OutsideProc, error) {
			calls++
			return nil, errors.New("ps failed")
		}, baseBrain)
		scan := func(ctx context.Context) map[string]OutsideHolder { return OutsideHolders(ctx, ports) }
		if cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("unexpected reachable on failed cold scan")
		}
		if cache.Reachable(outsideOtherTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("unexpected reachable on second cold-error lookup")
		}
		if calls != 1 {
			t.Fatalf("cold listProcs error bypassed TTL: calls = %d, want 1", calls)
		}
	})

	t.Run("clears_cache_when_valid_empty_scan_succeeds", func(t *testing.T) {
		var cache OutsideCache
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		ports := newPorts(baseProcs, baseBrain)
		scan := func(ctx context.Context) map[string]OutsideHolder { return OutsideHolders(ctx, ports) }
		if !cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("not reachable after initial whole scan")
		}
		ports.ListProcs = func(context.Context) (map[int]OutsideProc, error) {
			return map[int]OutsideProc{}, nil
		}
		cache.expire()
		if cache.Reachable(outsideTestID, now, OutsideListTTL, timeout, scan) {
			t.Fatal("still reachable after valid empty scan")
		}
	})
}

// Migrated from server/internal/node/agyoutside_test.go (#41307, W13-4E).
// A list scan cut short by its deadline keeps the last whole one instead of listing the terminal's row view only.
func TestAgyOutsideReachableKeepsTheLastWholeScan(t *testing.T) {
	var cache OutsideCache
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	if !cache.Reachable(outsideTestID, now, OutsideListTTL, 50*time.Millisecond, func(context.Context) map[string]OutsideHolder {
		return map[string]OutsideHolder{outsideTestID: {PID: 4242, Token: "tok-1"}}
	}) {
		t.Fatal("not reachable after a whole scan")
	}
	cache.expire()
	if !cache.Reachable(outsideTestID, now, OutsideListTTL, 20*time.Millisecond, func(ctx context.Context) map[string]OutsideHolder {
		<-ctx.Done()
		return map[string]OutsideHolder{}
	}) {
		t.Fatal("a scan cut short replaced the last whole one")
	}
}

func TestOutsideLSSelectsHealthyLoopbackPort(t *testing.T) {
	ports := OutsideHoldersPorts{
		Agent:   "agy",
		SelfPID: 99999,
		ListProcs: func(context.Context) (map[int]OutsideProc, error) {
			return map[int]OutsideProc{4242: {Cmd: "agy"}}, nil
		},
		ServerToken: func(context.Context, int) string { return "tok-1" },
		PresenceOf:  func(context.Context, int) string { return outsideTestID },
		BrainOpen:   func() (map[string][]int, bool) { return map[string][]int{outsideTestID: {4242}}, true },
	}
	var probed []string
	ls, ok := OutsideLS(t.Context(), outsideTestID, ports,
		func(context.Context, int) []OutsideListener {
			return []OutsideListener{
				{PID: 9999, Addr: "127.0.0.1", Port: 7001},
				{PID: 4242, Addr: "0.0.0.0", Port: 7002},
				{PID: 4242, Addr: "127.0.0.1", Port: 7003},
				{PID: 4242, Addr: "127.0.0.1", Port: 7004},
			}
		},
		func(addr string) bool { return addr != "0.0.0.0:7002" },
		func(_ context.Context, addr string) bool {
			probed = append(probed, addr)
			return addr == "127.0.0.1:7004"
		},
	)
	if !ok || ls.Addr != "127.0.0.1:7004" || ls.Token != "tok-1" {
		t.Fatalf("OutsideLS = (%+v, %v), want 127.0.0.1:7004 with tok-1", ls, ok)
	}
	if !slices.Equal(probed, []string{"127.0.0.1:7003", "127.0.0.1:7004"}) {
		t.Fatalf("probed = %v, want only holder loopback ports", probed)
	}
}
