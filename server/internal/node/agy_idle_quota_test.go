package node

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Drive the real sweep worker synchronously so an unsuccessful start settles at
// the exact test time. An accepted send still needs a separate runtime result.
func runQuotaCompact(t *testing.T, n *Node, id string) {
	t.Helper()
	if !n.tryAcquireAgyIdleSlot() {
		t.Fatal("no idle compaction slot")
	}
	n.runAgyIdleCompaction(t.Context(), n.runtimes.ownerOf(id), id)
}

func TestAgyQuotaBlocksPeerDuringCooldownAndProbe(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := setAgyIdleClock(n, at)
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000})
	first := proto.Session{SessionID: "agy-11111111-aaaa-bbbb-cccc-111111111111", Cwd: filepath.Join(n.home, "proj"),
		Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: at.Add(-time.Hour)}
	peer := first
	peer.SessionID = "agy-22222222-aaaa-bbbb-cccc-222222222222"
	for _, row := range []proto.Session{first, peer} {
		n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd})
	}
	pushAgyRow(t, n, host, first, peer)
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.send" {
			var p struct{ Text string }
			_ = json.Unmarshal(params, &p)
			if p.Text == "/compact" {
				return nil, &rpc.Error{Code: "usage_limit", Message: "Individual quota reached. Resets in 62h."}
			}
		}
		return map[string]bool{"ok": true}, nil
	}
	host.mu.Unlock()
	runQuotaCompact(t, n, first.SessionID)
	if got := len(host.got("session.send")); got != 1 {
		t.Fatalf("initial attempts = %d, want 1", got)
	}
	first.Rev++
	first.UpdatedAt = at.Add(time.Minute)
	pushAgyRow(t, n, host, first, peer)
	clock.set(at.Add(15*time.Minute - time.Nanosecond))
	runQuotaCompact(t, n, peer.SessionID)
	runQuotaCompact(t, n, first.SessionID)
	if got := len(host.got("session.send")); got != 1 {
		t.Fatalf("sent %d extra /compact requests during cooldown", got-1)
	}

	// Manual replenishment must be discoverable before the provider's reset hint.
	host.mu.Lock()
	host.answer = nil
	host.mu.Unlock()
	clock.set(at.Add(15 * time.Minute))
	runQuotaCompact(t, n, peer.SessionID)
	runQuotaCompact(t, n, first.SessionID)
	if got := len(host.got("session.send")); got != 2 || !n.runtimes.compacting(peer.SessionID) {
		t.Fatalf("expected only the peer probe at expiry, got %d total sends", got)
	}
	n.runtimes.compactionCheckpoint(n.runtimes.ownerOf(peer.SessionID), peer.SessionID)
	clock.set(at.Add(15*time.Minute + agyQuotaProbeLease))
	runQuotaCompact(t, n, first.SessionID)
	if got := len(host.got("session.send")); got != 2 {
		t.Fatalf("checkpoint or clock advance released a live probe: %d sends", got)
	}
	settleQuotaCompact(t, n, host, peer.SessionID, "")
}

func settleQuotaCompact(t *testing.T, n *Node, host *fakeRuntime, id, failure string) {
	t.Helper()
	if err := host.peer.Notify("session.compaction.settled", map[string]any{"session_id": id, "error": failure}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "idle worker to record the final result", func() bool {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		return n.agyIdleInFlight == 0
	})
}

func TestAgyQuotaFailedProbesAndManualReplenishment(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := setAgyIdleClock(n, now)
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 200_000})
	row := proto.Session{SessionID: "agy-33333333-aaaa-bbbb-cccc-333333333333", Cwd: filepath.Join(n.home, "proj"),
		Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: now.Add(-time.Hour)}
	n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	attempt := func(at time.Time, want int) {
		t.Helper()
		clock.set(at)
		runQuotaCompact(t, n, row.SessionID)
		if got := len(host.got("session.send")); got != want {
			t.Fatalf("at %s got %d attempts, want %d", at, got, want)
		}
	}
	attempt(now, 1)
	for i, minutes := range []int{15, 30, 60, 120, 120} {
		// Even a non-quota failure of a probe does not prove recovery.
		failure := "RESOURCE_EXHAUSTED (code 429): Third-party quota reached. Resets in 62h."
		if i == 1 {
			failure = "Compaction failed"
		}
		settleQuotaCompact(t, n, host, row.SessionID, failure)
		row.Rev++
		row.UpdatedAt = now.Add(time.Second)
		pushAgyRow(t, n, host, row)
		now = now.Add(time.Duration(minutes) * time.Minute)
		attempt(now.Add(-time.Nanosecond), i+1)
		attempt(now, i+2)
	}
	settleQuotaCompact(t, n, host, row.SessionID, "")
	// The successful compaction watermark still suppresses duplicate work.
	attempt(now.Add(time.Hour), 6)
}

func TestAgyQuotaPreInputKeepsDelivering(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	setAgyIdleClock(n, now)
	first := proto.Session{SessionID: "agy-44444444-aaaa-bbbb-cccc-444444444444", Cwd: filepath.Join(n.home, "proj"),
		Status: proto.StatusDone, Rev: 1, ContextTokens: 350_000, UpdatedAt: now.Add(-time.Hour)}
	peer := first
	peer.SessionID = "agy-55555555-aaaa-bbbb-cccc-555555555555"
	for _, row := range []proto.Session{first, peer} {
		n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd})
	}
	pushAgyRow(t, n, host, first, peer)
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		var p struct{ Text string }
		if method == "session.send" && json.Unmarshal(params, &p) == nil && p.Text == "/compact" {
			return nil, &rpc.Error{Code: "usage_limit", Message: "Unavailable"}
		}
		return map[string]bool{"ok": true}, nil
	}
	host.mu.Unlock()
	for _, row := range []proto.Session{first, peer} {
		if _, err := nodeCall(t, n, "session.send", map[string]any{
			"session_id": row.SessionID, "text": "continue", "client_msg_id": row.SessionID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	sends := host.got("session.send")
	if len(sends) != 3 {
		t.Fatalf("expected one failed compact and both inputs, got %d sends", len(sends))
	}
	for i, want := range []string{"/compact", "continue", "continue"} {
		var p struct{ Text string }
		if err := json.Unmarshal(sends[i], &p); err != nil || p.Text != want {
			t.Fatalf("send %d = %s, want %q", i, sends[i], want)
		}
	}
}

func TestAgyQuotaRestartLeaseAndPacing(t *testing.T) {
	const scope = "example-launcher"
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var state devicewire.AgyIdleQuotas
	failSave := true
	lostAck := false
	// Each restart uses a fresh node, its real state.load and a new RPC peer.
	restart := func(at time.Time) *Node {
		t.Helper()
		n, hub := runtimeNode(t)
		setAgyIdleClock(n, at)
		hub.mu.Lock()
		hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "state.load":
				var request struct {
					Quotas bool `json:"agy_idle_quotas"`
				}
				if json.Unmarshal(params, &request) != nil || !request.Quotas {
					return nil, errors.New("quota state was not requested"), true
				}
				return map[string]any{"agy_idle_quotas": state}, nil, true
			case devicewire.MethodSaveAgyIdleQuotas:
				if failSave {
					return nil, errors.New("storage unavailable"), true
				}
				var update devicewire.AgyIdleQuotas
				if err := json.Unmarshal(params, &update); err != nil {
					return nil, err, true
				}
				if update.Revision != state.Revision {
					return devicewire.SaveAgyIdleQuotasReply{State: state}, nil, true
				}
				state = update
				state.Revision++
				if lostAck {
					return nil, errors.New("lost acknowledgement"), true
				}
				return devicewire.SaveAgyIdleQuotasReply{Saved: true, State: state}, nil, true
			}
			return nil, nil, false
		}
		hub.mu.Unlock()
		if !n.fetchState(t.Context()) {
			t.Fatal("state.load failed")
		}
		return n
	}

	n := restart(start)
	p, ok := n.reserveAgyQuota(scope, start)
	if !ok || p.probe {
		t.Fatal("healthy account requires no quota store write")
	}
	n.finishAgyQuota(p, "example-session", false, true)
	if _, ok := n.reserveAgyQuota(scope, start.Add(time.Minute)); ok {
		t.Fatal("failed write discarded local cooldown")
	}
	mu.Lock()
	failSave = false
	mu.Unlock()
	n.flushAgyQuota()
	at := start.Add(15 * time.Minute)
	n = restart(at)
	if _, ok := n.reserveAgyQuota(scope, at.Add(-time.Nanosecond)); ok {
		t.Fatal("restart forgot cooldown")
	}
	if _, ok := n.reserveAgyQuota("another-launcher", start); !ok {
		t.Fatal("unrelated launcher blocked")
	}
	mu.Lock()
	lostAck = true
	mu.Unlock()
	if _, ok := n.reserveAgyQuota(scope, at); ok {
		t.Fatal("unacknowledged probe admitted")
	}
	mu.Lock()
	lostAck = false
	mu.Unlock()
	if _, ok := n.reserveAgyQuota(scope, at); ok {
		t.Fatal("a stale writer overwrote the lease")
	}

	at = at.Add(agyQuotaProbeLease)
	n = restart(at)
	if _, ok := n.reserveAgyQuota(scope, at.Add(-time.Nanosecond)); ok {
		t.Fatal("restart forgot live probe's lease")
	}
	const contenders = 32
	admitted := make(chan agyQuotaPermit, contenders)
	var wg sync.WaitGroup
	for range contenders {
		wg.Go(func() {
			if permit, ok := n.reserveAgyQuota(scope, at); ok {
				admitted <- permit
			}
		})
	}
	wg.Wait()
	if len(admitted) != 1 {
		t.Fatalf("admitted %d concurrent probes", len(admitted))
	}
	probe := <-admitted
	if !probe.probe {
		t.Fatal("admission after lease expiry was not a probe")
	}
	n.finishAgyQuota(probe, "example-session", true, false)
	n = restart(at)
	check := func(after time.Duration, want bool) {
		t.Helper()
		if permit, ok := n.reserveAgyQuota(scope, at.Add(after)); ok != want || permit.probe {
			t.Fatalf("recovery after %v: allowed=%v probe=%v, want allowed=%v", after, ok, permit.probe, want)
		}
	}
	check(10*time.Minute-time.Nanosecond, false)
	check(10*time.Minute, true)
	n = restart(at)
	check(time.Hour-time.Nanosecond, false)
	check(time.Hour, true)
	check(69*time.Minute, false)
	check(70*time.Minute, true)
	// A quiet hour returns the account to normal concurrency.
	check(2*time.Hour+11*time.Minute, true)
	check(2*time.Hour+11*time.Minute, true)

	// A stored failure with a lost reply makes the next write conflict even
	// when it belongs to a different account. Neither pause may disappear.
	a, okA := n.reserveAgyQuota("account-a", at)
	b, okB := n.reserveAgyQuota("account-b", at)
	if !okA || !okB {
		t.Fatal("unrelated accounts were not admitted")
	}
	mu.Lock()
	lostAck = true
	mu.Unlock()
	n.finishAgyQuota(a, "first", false, true)
	mu.Lock()
	lostAck = false
	mu.Unlock()
	n.finishAgyQuota(b, "second", false, true)
	if _, ok := n.reserveAgyQuota("account-b", at.Add(time.Minute)); ok {
		t.Fatal("revision conflict discarded another account's cooldown")
	}
	n.flushAgyQuota()
	n = restart(at)
	for _, key := range []string{"account-a", "account-b"} {
		if _, ok := n.reserveAgyQuota(key, at.Add(time.Minute)); ok {
			t.Fatalf("restart discarded %s cooldown after a lost acknowledgement", key)
		}
	}
}

func TestAgyQuotaFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Individual quota reached. Resets in 62h.", true},
		{"RESOURCE_EXHAUSTED (code 429): Third-party quota reached.", true},
		{"HTTP 429 Too Many Requests", true},
		{"rpc error: code = ResourceExhausted", true},
		{"usage_limit", true},
		{"Payment required for model", false},
		{"Please sign in", false},
		{"Verification Required", false},
		{"Request rejected (429) · upstream account capacity is temporarily unavailable", false},
		{"Failed to read session 14291", false},
		{"disk quota exceeded", false},
	} {
		if got := agyQuotaFailure(errors.New(tc.text)); got != tc.want {
			t.Errorf("quota failure for %q = %t, want %t", tc.text, got, tc.want)
		}
	}
}

func TestAgyQuotaLateParallelResultsAndProfiles(t *testing.T) {
	n, _, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := setAgyIdleClock(n, now)
	h := n.runtimes.ownerOf(runtimeCompactTestID)
	first := agyIdleQuotaScope(h, proto.Session{Launcher: "agy@one"})
	other := agyIdleQuotaScope(h, proto.Session{Launcher: "agy@two"})
	a, okA := n.reserveAgyQuota(first, now)
	b, okB := n.reserveAgyQuota(first, now)
	if !okA || !okB {
		t.Fatal("healthy starts were throttled")
	}
	n.finishAgyQuota(a, "one", false, true)
	n.finishAgyQuota(b, "two", false, true)
	if _, ok := n.reserveAgyQuota(other, now); !ok {
		t.Fatal("quota leaked to a different profile")
	}
	now = now.Add(15 * time.Minute)
	clock.set(now)
	probe, ok := n.reserveAgyQuota(first, now)
	if !ok || !probe.probe {
		t.Fatal("two in-flight refusals doubled the first cooldown")
	}
	n.finishAgyQuota(b, "two", true, false)
	if _, ok := n.reserveAgyQuota(first, now); ok {
		t.Fatal("a pre-outage success released the probe")
	}
	n.finishAgyQuota(probe, "one", true, false)
	n.finishAgyQuota(a, "one", false, true)
	if _, ok := n.reserveAgyQuota(first, now.Add(10*time.Minute)); !ok {
		t.Fatal("a pre-outage failure superseded a successful probe")
	}
}

func TestAgyQuotaStructuredSettlement(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	setAgyIdleClock(n, now)
	sameAgyIdleThresholds(n)
	// The fixture observes its default session before the fake clock starts.
	row := proto.Session{SessionID: "agy-66666666-aaaa-bbbb-cccc-666666666666", Cwd: filepath.Join(n.home, "proj"),
		Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: now.Add(-time.Hour)}
	n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	runQuotaCompact(t, n, row.SessionID)
	if len(host.got("session.send")) != 1 || !n.runtimes.compacting(row.SessionID) {
		t.Fatal("expected an in-flight compact before injecting the terminal error")
	}
	row.Rev++
	row.TurnErrorKind, row.TurnError = proto.TurnErrorUsageLimit, "Unavailable"
	pushAgyRow(t, n, host, row)
	waitFor(t, "typed compaction result", func() bool {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		return n.agyIdleInFlight == 0
	})
	owner := n.runtimes.ownerOf(row.SessionID)
	result, ok := owner.row(row.SessionID)
	if !ok || result.TurnErrorKind != proto.TurnErrorUsageLimit {
		t.Fatal("typed error did not reach the node")
	}
	scope := agyIdleQuotaScope(owner, result)
	if _, ok := n.reserveAgyQuota(scope, now.Add(6*time.Minute)); ok {
		t.Fatal("typed quota settlement was handled as a transient failure")
	}
}
