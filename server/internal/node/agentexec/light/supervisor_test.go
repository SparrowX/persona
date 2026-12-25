package light

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCompanionClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func newFakeCompanionClock() *fakeCompanionClock {
	return &fakeCompanionClock{now: time.Unix(1_700_000_000, 0)}
}

func (c *fakeCompanionClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeCompanionClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeCompanionClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.waits = append(c.waits, d)
	fired := make(chan time.Time, 1)
	fired <- c.now
	c.mu.Unlock()
	return fired
}

func (c *fakeCompanionClock) Recorded() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waits)
}

type lockedLogBuf struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedLogBuf) Logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fmt.Fprintf(&b.buf, format+"\n", args...)
}

func (b *lockedLogBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// #12848: a companion that exits before it ever reaches runtime.sock is logged with its exit status and how long it
// ran, and is retried with a wait that keeps doubling up to an hour instead of capping at a minute.
func TestCompanionSupervisorBacksOffNeverConnected(t *testing.T) {
	for _, tc := range []struct {
		label       string
		bin         string
		disabledEnv string
	}{
		{label: "kiro runtime", bin: "kiro-cli", disabledEnv: "PERSONA_BUILTIN_KIRO"},
		{label: "opencode runtime", bin: "opencode", disabledEnv: "PERSONA_BUILTIN_OPENCODE"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Setenv(tc.disabledEnv, "")
			clock := newFakeCompanionClock()
			logs := &lockedLogBuf{}
			const runs = 16
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var starts []time.Time
			sup := NewCompanionSupervisor(
				WithCompanionIdentity(tc.label, tc.bin, "external runtime", "builtin-test", tc.disabledEnv, "runtime.sock"),
				WithCompanionClock(clock.Now, clock.After),
				WithCompanionFindBin(func() string { return tc.bin }),
				WithCompanionLogger(logs.Logf),
			)
			sup.runner = func(context.Context, string, <-chan struct{}) (CompanionRun, error) {
				starts = append(starts, clock.Now())
				if len(starts) >= runs {
					cancel()
				}
				return NewCompanionRun(false, false, "exit status 0"), nil
			}

			sup.Loop(ctx, make(chan struct{}, 1))

			gotLog := logs.String()
			if !strings.Contains(gotLog, tc.label+": companion exited (exit status 0) after ") ||
				!strings.Contains(gotLog, "without connecting to runtime.sock") {
				t.Fatalf("missing never-connected log:\n%s", gotLog)
			}
			inFirstHour := 0
			for _, at := range starts {
				if at.Sub(starts[0]) < time.Hour {
					inFirstHour++
				}
			}
			if inFirstHour > 13 {
				t.Fatalf("%d starts within the first hour, want at most 13 (waits %v)", inFirstHour, clock.Recorded())
			}
			waits := clock.Recorded()
			if len(waits) < runs-1 || waits[0] != time.Second || waits[1] != 2*time.Second || waits[runs-2] != time.Hour {
				t.Fatalf("waits %v, want doubling from 1s capped at 1h", waits)
			}
		})
	}
}

func TestCompanionSupervisorConnectedMinuteCapAndSteadyReset(t *testing.T) {
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")
	clock := newFakeCompanionClock()
	logs := &lockedLogBuf{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const runs = 10
	count := 0
	sup := NewCompanionSupervisor(
		WithCompanionIdentity("opencode runtime", "opencode", "external opencode runtime", "builtin-opencode", "PERSONA_BUILTIN_OPENCODE", "runtime.sock"),
		WithCompanionClock(clock.Now, clock.After),
		WithCompanionFindBin(func() string { return "opencode" }),
		WithCompanionLogger(logs.Logf),
	)
	sup.runner = func(context.Context, string, <-chan struct{}) (CompanionRun, error) {
		count++
		if count == 8 {
			// A run lasting past steady (5m) must reset wait back to 1s.
			clock.Advance(6 * time.Minute)
		}
		if count >= runs {
			cancel()
		}
		return NewCompanionRun(false, true, "exit status 0"), nil
	}

	sup.Loop(ctx, make(chan struct{}, 1))

	if strings.Contains(logs.String(), "without connecting") {
		t.Fatalf("connected companion logged as never connecting:\n%s", logs.String())
	}
	waits := clock.Recorded()
	if len(waits) != runs-1 {
		t.Fatalf("got %d waits (%v), want %d", len(waits), waits, runs-1)
	}
	// Run 1..7 double up to 1m cap; run 8 was steady (>5m), so wait[7] resets to 1s, then wait[8] doubles to 2s.
	if waits[0] != time.Second || waits[6] != time.Minute || slices.Max(waits) != time.Minute {
		t.Fatalf("connected waits %v, want cap at 1m", waits)
	}
	if waits[7] != time.Second || waits[8] != 2*time.Second {
		t.Fatalf("steady run did not reset wait: %v", waits)
	}
}

func TestCompanionSupervisorDisabledMissingAndExternalWake(t *testing.T) {
	t.Setenv("PERSONA_BUILTIN_KIRO", "0")
	wake := make(chan struct{}, 1)
	started := make(chan string, 2)
	var mu sync.Mutex
	bin := ""
	external := true

	ctx, cancel := context.WithCancel(t.Context())
	sup := NewCompanionSupervisor(
		WithCompanionIdentity("kiro runtime", "kiro-cli", "external Kiro companion", "builtin-kiro", "PERSONA_BUILTIN_KIRO", "runtime.sock"),
		WithCompanionTimings(time.Millisecond, time.Minute, time.Hour, 30*time.Second, time.Minute, time.Second),
		WithCompanionFindBin(func() string {
			mu.Lock()
			defer mu.Unlock()
			return bin
		}),
		WithCompanionPeers(func() bool {
			mu.Lock()
			defer mu.Unlock()
			return external
		}, nil),
	)
	sup.runner = func(_ context.Context, gotBin string, _ <-chan struct{}) (CompanionRun, error) {
		started <- gotBin
		cancel()
		return NewCompanionRun(false, true, "exit status 0"), nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.Loop(ctx, wake)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Re-enable switch, supply binary, still blocked by external companion until external leaves and wake fires.
	t.Setenv("PERSONA_BUILTIN_KIRO", "")
	mu.Lock()
	bin = "/opt/bin/kiro-cli"
	mu.Unlock()
	wake <- struct{}{}
	select {
	case b := <-started:
		t.Fatalf("started %q while external companion was active", b)
	case <-time.After(30 * time.Millisecond):
	}

	mu.Lock()
	external = false
	mu.Unlock()
	wake <- struct{}{}
	select {
	case got := <-started:
		if got != "/opt/bin/kiro-cli" {
			t.Fatalf("started with %q, want /opt/bin/kiro-cli", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor did not wake after external companion disconnected")
	}
	<-done
}

func TestCompanionSupervisorMissingNodeJSLoggedOnce(t *testing.T) {
	t.Setenv("PERSONA_BUILTIN_KIRO", "")
	clock := newFakeCompanionClock()
	logs := &lockedLogBuf{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	runs := 0
	sup := NewCompanionSupervisor(
		WithCompanionIdentity("kiro runtime", "kiro-cli", "external Kiro companion", "builtin-kiro", "PERSONA_BUILTIN_KIRO", "runtime.sock"),
		WithCompanionClock(clock.Now, clock.After),
		WithCompanionFindBin(func() string { return "kiro-cli" }),
		WithCompanionLogger(logs.Logf),
	)
	sup.runner = func(context.Context, string, <-chan struct{}) (CompanionRun, error) {
		runs++
		if runs >= 4 {
			cancel()
		}
		return CompanionRun{}, errors.New("no Node.js found (set PERSONA_NODEJS)")
	}

	sup.Loop(ctx, make(chan struct{}, 1))

	if n := strings.Count(logs.String(), "no Node.js found"); n != 1 {
		t.Fatalf("missing Node.js logged %d times, want 1:\n%s", n, logs.String())
	}
}

func TestCompanionSupervisorRunOnceYieldsAndDropsBuiltin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	logs := &lockedLogBuf{}
	wake := make(chan struct{}, 1)
	ready := make(chan struct{}, 1)
	var mu sync.Mutex
	external := false
	dropped := false
	watched := false
	startedInstance := ""
	endedInstance := ""

	sup := NewCompanionSupervisor(
		WithCompanionIdentity("kiro runtime", "kiro-cli", "external Kiro companion", "builtin-kiro", "PERSONA_BUILTIN_KIRO", "runtime.sock"),
		WithCompanionTimings(time.Millisecond, time.Minute, time.Hour, time.Second, time.Minute, time.Second),
		WithCompanionCommand(func(_ context.Context, _, _ string) (*exec.Cmd, error) {
			return exec.Command("/bin/sh", "-c", "trap 'exit 0' TERM; echo companion-ready; while :; do sleep 0.02; done"), nil
		}),
		WithCompanionPeers(nil, func(instance string) (bool, func()) {
			mu.Lock()
			defer mu.Unlock()
			if !external {
				return false, nil
			}
			return true, func() {
				mu.Lock()
				dropped = true
				mu.Unlock()
			}
		}),
		WithCompanionHelloHooks(
			func(inst string) {
				mu.Lock()
				startedInstance = inst
				mu.Unlock()
			},
			func(inst string) {
				mu.Lock()
				endedInstance = inst
				mu.Unlock()
			},
			func(string) bool { return true },
			func(context.Context) func() {
				mu.Lock()
				watched = true
				mu.Unlock()
				return func() {}
			},
		),
		WithCompanionLogger(func(format string, args ...any) {
			logs.Logf(format, args...)
			if strings.Contains(fmt.Sprintf(format, args...), "companion-ready") {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
		}),
	)

	ctx, cancel := context.WithCancel(t.Context())
	triggerDone := make(chan struct{})
	go func() {
		defer close(triggerDone)
		select {
		case <-ready:
			mu.Lock()
			external = true
			mu.Unlock()
			wake <- struct{}{}
		case <-ctx.Done():
		}
	}()
	defer func() {
		cancel()
		<-triggerDone
	}()

	run, err := sup.RunOnce(ctx, "/opt/bin/kiro-cli", wake)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if !run.Yielded() || !run.Connected() {
		t.Fatalf("RunOnce = (yielded=%v, connected=%v), want (true, true)", run.Yielded(), run.Connected())
	}
	mu.Lock()
	defer mu.Unlock()
	if !dropped || !watched {
		t.Fatalf("dropped=%v watched=%v, want both true", dropped, watched)
	}
	if startedInstance == "" || endedInstance != startedInstance {
		t.Fatalf("instance lifecycle mismatch: started=%q ended=%q", startedInstance, endedInstance)
	}
	if !strings.Contains(logs.String(), "yielding to external Kiro companion") {
		t.Fatalf("missing yield log:\n%s", logs.String())
	}
}
