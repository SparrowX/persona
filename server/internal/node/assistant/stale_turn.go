package assistant

import (
	"context"
	"errors"
	"time"
)

const (
	// DefaultStaleTurnQuiet is how long a working process prints nothing before
	// its turn is checked against the runtime's own record.
	DefaultStaleTurnQuiet = 2 * time.Minute
	// DefaultStaleTurnRecheck throttles repeated stale-turn probes on the same process.
	DefaultStaleTurnRecheck = 30 * time.Second
	// DefaultCodexStaleTimeout is how long a Codex turn must stay quiet before
	// a timed-out thread/read probe may recycle a wedged process.
	DefaultCodexStaleTimeout = 10 * time.Minute
	// DefaultCodexProbeTimeout bounds a single Codex thread/read or task-sync probe.
	DefaultCodexProbeTimeout = 5 * time.Second
)

// StaleTurnTiming holds the immutable inactivity thresholds for stale-turn
// reconciliation. The zero value carries zero durations; callers use
// DefaultStaleTurnTiming or NewStaleTurnTiming.
type StaleTurnTiming struct {
	quiet        time.Duration
	recheck      time.Duration
	codexTimeout time.Duration
	probeTimeout time.Duration
}

// DefaultStaleTurnTiming returns the production stale-turn reconciliation thresholds.
func DefaultStaleTurnTiming() StaleTurnTiming {
	return StaleTurnTiming{
		quiet:        DefaultStaleTurnQuiet,
		recheck:      DefaultStaleTurnRecheck,
		codexTimeout: DefaultCodexStaleTimeout,
		probeTimeout: DefaultCodexProbeTimeout,
	}
}

// NewStaleTurnTiming constructs custom stale-turn thresholds.
func NewStaleTurnTiming(quiet, recheck, codexTimeout, probeTimeout time.Duration) StaleTurnTiming {
	return StaleTurnTiming{
		quiet:        quiet,
		recheck:      recheck,
		codexTimeout: codexTimeout,
		probeTimeout: probeTimeout,
	}
}

func (t StaleTurnTiming) Quiet() time.Duration        { return t.quiet }
func (t StaleTurnTiming) Recheck() time.Duration      { return t.recheck }
func (t StaleTurnTiming) CodexTimeout() time.Duration { return t.codexTimeout }
func (t StaleTurnTiming) ProbeTimeout() time.Duration { return t.probeTimeout }

// StaleWorking reports whether a process looks busy only because of a turn or
// held input (not compaction, manual control, or live background tasks).
func StaleWorking(busy, hasHeldInput, compacting, manual bool, taskCount int) bool {
	return (busy || hasHeldInput) && !compacting && !manual && taskCount == 0
}

// StaleCheckDue reports whether a working process has stayed quiet long enough
// and cleared the recheck throttle to run a stale-turn probe.
func StaleCheckDue(working bool, quiet time.Duration, now, lastLooked time.Time, timing StaleTurnTiming) bool {
	return working && quiet >= timing.quiet && now.Sub(lastLooked) >= timing.recheck
}

// ClaudeRuntimeRecordIdle reports whether Claude Code's own session file says
// the process has been idle (or shell-idle) for at least the stale quiet window.
func ClaudeRuntimeRecordIdle(status string, since, now time.Time, ok bool, timing StaleTurnTiming) bool {
	return ok && (status == "idle" || status == "shell") && !since.IsZero() && now.Sub(since) >= timing.quiet
}

// CanReconcileCodexTurn reports whether a Codex process is eligible for
// stale-turn probing or quiet-turn commit.
func CanReconcileCodexTurn(sameProc, recovering, alive, stopped, busy, compacting, manual bool, asksLen, readingCount int, hasHeldInput bool) bool {
	return sameProc && !recovering && alive && !stopped &&
		busy && !compacting && !manual && asksLen == 0 &&
		readingCount == 0 && !hasHeldInput
}

const (
	codexProbeNone uint8 = iota
	codexProbeReconcile
	codexProbeRecycle
	codexProbeLogError
)

// CodexProbeDecision is the closed outcome of a Codex stale-turn thread/read
// probe. The zero value takes no action.
type CodexProbeDecision struct {
	kind uint8
}

func (d CodexProbeDecision) Reconcile() bool { return d.kind == codexProbeReconcile }
func (d CodexProbeDecision) Recycle() bool   { return d.kind == codexProbeRecycle }
func (d CodexProbeDecision) LogError() bool  { return d.kind == codexProbeLogError }

// ClassifyCodexProbeOutcome decides whether a Codex stale-turn probe should
// reconcile an idle turn, recycle a timed-out wedged process, log a transient
// RPC error, or take no action.
func ClassifyCodexProbeOutcome(inProgress bool, err error, quiet time.Duration, timing StaleTurnTiming) CodexProbeDecision {
	switch {
	case err == nil:
		if !inProgress {
			return CodexProbeDecision{kind: codexProbeReconcile}
		}
		return CodexProbeDecision{kind: codexProbeNone}
	case errors.Is(err, context.DeadlineExceeded):
		if quiet >= timing.codexTimeout {
			return CodexProbeDecision{kind: codexProbeRecycle}
		}
		return CodexProbeDecision{kind: codexProbeNone}
	default:
		return CodexProbeDecision{kind: codexProbeLogError}
	}
}
