package memguard

import (
	"fmt"
	"runtime/debug"
	"testing"
	"time"
)

// stagePolicyGlobals installs a controlled elevated limit with a fresh base.
func stagePolicyGlobals(t *testing.T, softLimit, baseLimit int64, live, nonHeap uint64) {
	t.Helper()
	saveMemguardGlobals(t)
	cur := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	mu.Lock()
	active = Status{
		LimitBytes:   softLimit,
		LimitMiB:     int(softLimit / MiB),
		GOGC:         DefaultGOGC,
		Source:       "default+headroom",
		HardCapBytes: FallbackCeilingMiB * MiB,
		CapSource:    CapSourceFallbackCeiling,
	}
	baseLimitBytes = baseLimit
	baseSource = "default"
	lastReclaim = time.Time{}
	lastHeadroomEval = time.Time{}
	lastHeadroomGC = time.Time{}
	nowFn = func() time.Time { return cur }
	reclaimGCFn = func() (uint64, uint64) { return live, nonHeap }
	activeLogf = nil
	mu.Unlock()
	debug.SetMemoryLimit(softLimit)
}

// TestStageHysteresisConvergesNearBand verifies the 8% stage policy lowers a
// 512 MiB burst limit for the production post-GC range where the legacy 20%
// policy held the limit, while keeping a minimum 16 MiB step.
func TestStageHysteresisConvergesNearBand(t *testing.T) {
	cases := []struct {
		live    uint64
		nonHeap uint64
	}{
		{uint64(268 * MiB), uint64(21 * MiB)},
		{uint64(270 * MiB), uint64(21 * MiB)},
		{uint64(272 * MiB), uint64(22 * MiB)},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("live=%dMiB", tc.live/uint64(MiB))
		t.Run(name, func(t *testing.T) {
			const soft = 512 * MiB
			const base = 256 * MiB
			stagePolicyGlobals(t, soft, base, tc.live, tc.nonHeap)

			// Legacy 0.80 band: desired = 1.5*live + nonHeap >= 409.6 MiB, so it holds.
			if _, lowered := ComputeReclaimDownLimit(soft, base, 0, tc.live, tc.nonHeap, DefaultGOGC); lowered {
				t.Fatalf("legacy policy should hold at live=%d", tc.live/uint64(MiB))
			}
			// Stage 0.92 band lowers to the desired headroom, well over 16 MiB below current.
			target, lowered := ComputeReclaimDownLimitWithPolicy(soft, base, 0, tc.live, tc.nonHeap,
				DefaultGOGC, ReclaimDownStageHysteresisRatio, MinStageDownConvergeBytes)
			if !lowered {
				t.Fatalf("stage policy should lower at live=%d nonHeap=%d", tc.live/uint64(MiB), tc.nonHeap/uint64(MiB))
			}
			if target >= soft-MinStageDownConvergeBytes {
				t.Fatalf("target %d MiB must be at least 16 MiB below %d MiB", target/MiB, soft/MiB)
			}
			if target < base {
				t.Fatalf("target %d below base %d", target, base)
			}
		})
	}
}

// TestStagePolicyDoesNotJitterSmallSteps ensures a reduction smaller than the
// minimum step is not applied and repeated convergences are stable.
func TestStagePolicyDoesNotJitterSmallSteps(t *testing.T) {
	const soft = 512 * MiB
	const base = 256 * MiB
	// desired lands just under the 0.92 threshold but within 16 MiB of soft.
	live := uint64(318 * MiB)
	nonHeap := uint64(20 * MiB)
	_, lowered := ComputeReclaimDownLimitWithPolicy(soft, base, 0, live, nonHeap,
		DefaultGOGC, ReclaimDownStageHysteresisRatio, MinStageDownConvergeBytes)
	if lowered {
		t.Fatal("a sub-16 MiB reduction must not be applied")
	}

	stagePolicyGlobals(t, soft, base, uint64(240*MiB), uint64(20*MiB))
	if !ReclaimCritical("daily:post_commit") {
		t.Fatal("critical reclaim should run")
	}
	first := Current().LimitBytes
	if first >= soft-MinStageDownConvergeBytes {
		t.Fatalf("expected first critical converge, got %d MiB", first/MiB)
	}
	// Same live stats immediately again: target equals current, no further move.
	if !ReclaimCritical("daily:post_commit") {
		t.Fatal("critical reclaim should still execute (no cooldown)")
	}
	if got := Current().LimitBytes; got != first {
		t.Fatalf("repeated converge moved limit from %d to %d", first, got)
	}
}

// TestCriticalReclaimBypassesCooldown verifies inside the ordinary
// 30s cooldown a normal Reclaim is skipped, while the commit-boundary path
// still converges.
func TestCriticalReclaimBypassesCooldown(t *testing.T) {
	const soft = 512 * MiB
	const base = 256 * MiB
	stagePolicyGlobals(t, soft, base, uint64(240*MiB), uint64(20*MiB))

	mu.Lock()
	lastReclaim = nowFn().Add(-time.Second) // inside ReclaimCooldown
	mu.Unlock()

	if Reclaim("ordinary-phase") {
		t.Fatal("ordinary Reclaim must be suppressed inside cooldown")
	}
	if got := Current().LimitBytes; got != soft {
		t.Fatalf("ordinary reclaim changed limit to %d MiB during cooldown", got/MiB)
	}
	if !ReclaimCritical("daily:post_commit") {
		t.Fatal("critical reclaim must run despite cooldown")
	}
	if got := Current().LimitBytes; got >= soft {
		t.Fatalf("critical reclaim did not converge: %d MiB", got/MiB)
	}
	if got := debug.SetMemoryLimit(-1); got >= soft {
		t.Fatalf("runtime limit not lowered: %d MiB", got/MiB)
	}

	// Ordinary cooldown state is untouched by the critical path.
	mu.Lock()
	last := lastReclaim
	mu.Unlock()
	if !last.Equal(nowFn().Add(-time.Second)) {
		t.Fatal("critical reclaim must not advance the ordinary cooldown timestamp")
	}
}

// TestPostBuildScavengeConvergesLimit verifies the post-build callback
// GC/OS release is followed by down-convergence.
func TestPostBuildScavengeConvergesLimit(t *testing.T) {
	const soft = 512 * MiB
	const base = 256 * MiB
	stagePolicyGlobals(t, soft, base, uint64(230*MiB), uint64(18*MiB))

	defaultPostBuildScavenge("pool_build")
	if got := Current().LimitBytes; got >= soft-MinStageDownConvergeBytes {
		t.Fatalf("post-build scavenge did not converge: %d MiB", got/MiB)
	}
	if got := debug.SetMemoryLimit(-1); got >= soft {
		t.Fatalf("runtime limit not lowered after post-build scavenge: %d MiB", got/MiB)
	}
}

// TestRunPostBuildScavengeInvokesConvergence exercises the timer-driven entry
// point with the production callback.
func TestRunPostBuildScavengeInvokesConvergence(t *testing.T) {
	const soft = 512 * MiB
	const base = 256 * MiB
	stagePolicyGlobals(t, soft, base, uint64(230*MiB), uint64(18*MiB))

	postBuildMu.Lock()
	origGen := postBuildGen
	origPending := postBuildPending
	origBusy := postBuildBusy
	origPhase := postBuildPhase
	origLastRun := postBuildLastRun
	origFn := postBuildFreeFn
	gen := postBuildGen + 1
	postBuildGen = gen
	postBuildPending = true
	postBuildBusy = 0
	postBuildPhase = "pool_build"
	postBuildLastRun = time.Time{}
	fn := postBuildFreeFn
	postBuildMu.Unlock()
	t.Cleanup(func() {
		postBuildMu.Lock()
		postBuildGen = origGen
		postBuildPending = origPending
		postBuildBusy = origBusy
		postBuildPhase = origPhase
		postBuildLastRun = origLastRun
		postBuildFreeFn = origFn
		postBuildMu.Unlock()
	})
	if fn == nil {
		t.Fatal("post-build free function not initialized")
	}
	runPostBuildScavenge(gen, "pool_build", true)
	if got := Current().LimitBytes; got >= soft {
		t.Fatalf("timer-driven post-build pass did not converge: %d MiB", got/MiB)
	}
}

// TestReclaimCriticalAndPostBuildScavengeRaceSafe exercises concurrent updates
// to reclaimGCFn alongside ReclaimCritical and defaultPostBuildScavenge under -race.
func TestReclaimCriticalAndPostBuildScavengeRaceSafe(t *testing.T) {
	const soft = 512 * MiB
	const base = 256 * MiB
	stagePolicyGlobals(t, soft, base, uint64(220*MiB), uint64(18*MiB))

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 40; i++ {
			mu.Lock()
			if i%2 == 0 {
				reclaimGCFn = func() (uint64, uint64) { return uint64(220 * MiB), uint64(18 * MiB) }
			} else {
				reclaimGCFn = func() (uint64, uint64) { return uint64(230 * MiB), uint64(18 * MiB) }
			}
			mu.Unlock()
		}
	}()
	for i := 0; i < 40; i++ {
		ReclaimCritical("race:commit")
		defaultPostBuildScavenge("race:pool")
	}
	<-done
}
