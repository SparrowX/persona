package runtimeextras

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageRetryAndNegotiation(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	b := proto.UsageBucket{Minute: now.Unix(), Agent: "runtime", Model: "exact-id", Launcher: "local", Dir: "~/repo",
		Input: 7, Output: 17, CacheRead: 11, CacheWrite: 13, Requests: 1}
	var u UsageReports
	u.Record(1, "first", "req", now, now, b)
	u.Record(1, "first", "req", now, now, b)
	u.Record(1, "second", "req", now, now, b)
	sends := 0
	u.Flush(false, func(bs []proto.UsageReportBucket) error {
		sends++
		if len(bs) != 1 || bs[0].Sessions != nil || bs[0].Requests != 2 {
			t.Fatalf("legacy retry: %+v", bs)
		}
		return errors.New("disconnected")
	})
	u.Flush(true, func(bs []proto.UsageReportBucket) error {
		sends++
		want := proto.UsageCounts{Input: 7, Output: 17, CacheRead: 11, CacheWrite: 13, Requests: 1}
		if len(bs) != 1 || len(bs[0].Sessions) != 2 || bs[0].Sessions["first"] != want || bs[0].Sessions["second"] != want || bs[0].Requests != 2 || bs[0].Output != 34 {
			t.Fatalf("partition on retry: %+v", bs)
		}
		return nil
	})
	u.Flush(true, func([]proto.UsageReportBucket) error { t.Fatal("duplicate flush"); return nil })
	if sends != 2 {
		t.Fatalf("got %d flushes", sends)
	}
}

func intPtr(v int) *int { return &v }

func TestCacheReadAttributionDistinguishesMissingFromExplicitZero(t *testing.T) {
	tests := []struct {
		name   string
		read   *int
		state  string
		tokens int
	}{
		{name: "field absent", read: nil, state: CacheReadUnknown, tokens: 0},
		{name: "explicit zero", read: intPtr(0), state: CacheReadExplicitZero, tokens: 0},
		{name: "reported", read: intPtr(1234), state: CacheReadReported, tokens: 1234},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, tokens := CacheReadAttribution(tc.read)
			if state != tc.state || tokens != tc.tokens {
				t.Fatalf("got (%s,%d), want (%s,%d)", state, tokens, tc.state, tc.tokens)
			}
		})
	}
}

func TestCacheWriteAttributionDistinguishesMissingFromZero(t *testing.T) {
	if known, tokens := CacheWriteAttribution(nil); known || tokens != 0 {
		t.Fatalf("absent field: got known=%t tokens=%d, want unknown 0", known, tokens)
	}
	if known, tokens := CacheWriteAttribution(intPtr(0)); !known || tokens != 0 {
		t.Fatalf("explicit zero: got known=%t tokens=%d, want known 0", known, tokens)
	}
	if known, tokens := CacheWriteAttribution(intPtr(42)); !known || tokens != 42 {
		t.Fatalf("reported write: got known=%t tokens=%d", known, tokens)
	}
}

func TestClassifySessionKind(t *testing.T) {
	tests := []struct {
		name                    string
		main, leader, space, bg bool
		want                    string
	}{
		{name: "background wins", main: true, leader: true, space: true, bg: true, want: SessionBackground},
		{name: "main", main: true, want: SessionMain},
		{name: "leader", leader: true, want: SessionLeader},
		{name: "space", space: true, want: SessionSpace},
		{name: "ordinary", want: SessionOrdinary},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifySessionKind(tc.main, tc.leader, tc.space, tc.bg); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifyWorkerStart(t *testing.T) {
	tests := []struct {
		name            string
		first, handover bool
		exitReason      string
		want            string
	}{
		{name: "reuse", first: false, handover: true, exitReason: "idle", want: WorkerReuse},
		{name: "handover", first: true, handover: true, want: WorkerRunnerHandover},
		{name: "post eviction", first: true, exitReason: WorkerExitIdle, want: WorkerPostEvictionRestart},
		{name: "cold", first: true, want: WorkerColdStart},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyWorkerStart(tc.first, tc.handover, tc.exitReason); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorkerAttributionExitConsumedOnce(t *testing.T) {
	ResetWorkerAttributions()
	t.Cleanup(ResetWorkerAttributions)
	const id = "11111111-1111-4111-8111-111111111111"
	at := time.Now()
	RecordWorkerExit(id, WorkerExitIdle, at, 2500, "compacted_before_release")
	if got := defaultWorkerAttributions.exits[id].detail; got != "compacted_before_release" {
		t.Fatalf("detail not recorded: %q", got)
	}
	kind, reason, idleMS, ok := ConsumeWorkerStart(id, false, true)
	if !ok || kind != WorkerPostEvictionRestart || reason != WorkerExitIdle || idleMS != 2500 {
		t.Fatalf("first consume: kind=%s reason=%s idle=%d ok=%t", kind, reason, idleMS, ok)
	}
	// The exit is consumed: a second first-request classification is cold.
	kind, _, _, ok = ConsumeWorkerStart(id, false, true)
	if ok || kind != WorkerColdStart {
		t.Fatalf("second consume: kind=%s ok=%t, want cold and no exit", kind, ok)
	}
}

func TestWorkerAttributionHandoverWinsAndDoesNotConsumeExit(t *testing.T) {
	ResetWorkerAttributions()
	t.Cleanup(ResetWorkerAttributions)
	const id = "22222222-2222-4222-8222-222222222222"
	RecordWorkerExit(id, WorkerExitCapacity, time.Now(), 100, "")
	kind, _, _, ok := ConsumeWorkerStart(id, true, true)
	if kind != WorkerRunnerHandover || ok {
		t.Fatalf("got kind=%s exit=%t, want runner_handover", kind, ok)
	}
	// The runner marker is per-process; the exit record stays for a later process.
	kind, reason, _, ok := ConsumeWorkerStart(id, false, true)
	if kind != WorkerPostEvictionRestart || !ok || reason != WorkerExitCapacity {
		t.Fatalf("follow-up: kind=%s reason=%s ok=%t", kind, reason, ok)
	}
}

func TestWorkerAttributionReuseDoesNotConsumeExit(t *testing.T) {
	ResetWorkerAttributions()
	t.Cleanup(ResetWorkerAttributions)
	const id = "33333333-3333-4333-8333-333333333333"
	RecordWorkerExit(id, WorkerExitEnvChanged, time.Now(), 10, "")
	kind, _, _, ok := ConsumeWorkerStart(id, false, false)
	if kind != WorkerReuse || ok {
		t.Fatalf("reuse: kind=%s ok=%t", kind, ok)
	}
	kind, _, _, ok = ConsumeWorkerStart(id, false, true)
	if kind != WorkerPostEvictionRestart || !ok {
		t.Fatalf("first request after reuse: kind=%s ok=%t", kind, ok)
	}
}

func TestRequestAttributionFieldsArePrivacySafe(t *testing.T) {
	attr := NewRequestAttribution(
		true,
		WorkerPostEvictionRestart,
		SessionSpace,
		"claude",
		"linux:123456",
		123,
		CacheReadExplicitZero,
		0,
		true,
		9,
		WorkerExitIdle,
		4000,
	)
	got := attr.Fields()
	for _, want := range []string{
		"first_request=true", "start_type=post_eviction_restart", "session_type=space",
		"runtime=claude", "generation=linux:123456", "context_tokens=123",
		"cache_read_state=explicit_zero", "cache_read=0",
		"cache_write_state=reported", "cache_write=9",
		"exit_reason=idle", "idle_ms=4000",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("fields %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "sk-") || strings.Contains(strings.ToLower(got), "secret") {
		t.Fatalf("attribution leaked free text: %q", got)
	}
}

func TestClassifyCategoriesTransition(t *testing.T) {
	tests := []struct {
		name                   string
		haveValue, wantValue   string
		haveKnown, wantKnown   bool
		wantKind               string
		wantAdded, wantRemoved []string
	}{
		{name: "unknown required", haveValue: "health", haveKnown: true, wantKnown: false, wantKind: CategoriesUnknown},
		{name: "unknown process attestation", haveKnown: false, wantValue: "health", wantKnown: true, wantKind: CategoriesUnknown},
		{name: "new restriction", haveValue: "health", haveKnown: true, wantValue: "finance,health", wantKnown: true, wantKind: CategoriesAddedRestrictions, wantAdded: []string{"finance"}},
		{name: "relaxed", haveValue: "finance,health", haveKnown: true, wantValue: "health", wantKnown: true, wantKind: CategoriesRelaxed, wantRemoved: []string{"finance"}},
		{name: "unchanged", haveValue: "health", haveKnown: true, wantValue: "health", wantKnown: true, wantKind: CategoriesUnchanged},
		{name: "invalid token is unknown", haveValue: "health", haveKnown: true, wantValue: "", wantKnown: false, wantKind: CategoriesUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kind, added, removed := ClassifyCategoriesTransition(tc.haveValue, tc.haveKnown, tc.wantValue, tc.wantKnown)
			if kind != tc.wantKind {
				t.Fatalf("kind=%q want %q (added=%v removed=%v)", kind, tc.wantKind, added, removed)
			}
			if strings.Join(added, ",") != strings.Join(tc.wantAdded, ",") {
				t.Errorf("added=%v want %v", added, tc.wantAdded)
			}
			if strings.Join(removed, ",") != strings.Join(tc.wantRemoved, ",") {
				t.Errorf("removed=%v want %v", removed, tc.wantRemoved)
			}
		})
	}
}

func TestCategoriesAttributionFormatIsSummaryOnly(t *testing.T) {
	got := FormatCategoriesAttribution(CategoriesAddedRestrictions, true, []string{"health", "finance"}, nil, true)
	for _, want := range []string{
		"kind=added_restrictions", "known=true", "added=[health,finance]", "removed=[]", "stricter_live=true",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("format %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "USER_PROMPT_MARKER") {
		t.Fatalf("categories format leaked prompt text: %q", got)
	}
}

func TestCategoriesAttributionFromProcessStart(t *testing.T) {
	got := CategoriesAttribution("health", true, "finance,health", true, true)
	for _, want := range []string{"kind=added_restrictions", "known=true", "added=[finance]", "stricter_live=true"} {
		if !strings.Contains(got, want) {
			t.Fatalf("attribution %q missing %q", got, want)
		}
	}
}

func TestCategoriesChangeWordKeepsExistingWords(t *testing.T) {
	if got := CategoriesChangeWord("health", true, "", false, true); !strings.HasPrefix(got, "are not known yet ") {
		t.Fatalf("unknown word: %q", got)
	}
	got := CategoriesChangeWord("health", true, "finance,health", true, true)
	if !strings.HasPrefix(got, "grew ") || !strings.Contains(got, "added=[finance]") {
		t.Fatalf("grown word: %q", got)
	}
}
