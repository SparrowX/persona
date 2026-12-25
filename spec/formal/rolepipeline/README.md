# RolePipeline - bounded TLA+ model of the collaboration role pipeline

This directory holds the Wave 3 D2 Part 2 bounded TLA+ model and real-code trace
refinement module for `server/internal/assistant/rolepipeline` (issue #40625).
It models the two-stage collaboration pipeline protocol: stage progression, the
rework round cap, terminal absorption, the durable delivery handoff claim and
release lifecycle, the parallel read-only verification seats, and the
`EffectiveState` / `ObservesLive` projection fence.

The model is a specification and refinement harness, not a replacement for the
Go tests. Every modeled transition maps to a real exported declaration in
`server/internal/assistant/rolepipeline`; the JSONL traces are emitted by real
calls to those declarations and then checked against the fresh TLC transition
graph.

- Checker: TLC in `tla2tools.jar` v1.8.0 (official release), SHA-256
  `146093074e502bcb04763af8c32bb70d29f7ce7bc1a0f1107b139725385dcf89`, on
  OpenJDK 21.0.13.1 (tested on an Apple M1 Max with macOS Bash 3.2.57).
- Lane: local opt-in only, invoked by
  `/bin/bash scripts/ci/verify_formal_rolepipeline.sh`. It is not wired into any
  hosted GitHub Actions workflow or `verify_dual_track.sh`, adds no tier-core
  production file, commits no `.jar`, `.jsonl` or `.fail` artifact, installs no
  tool, and uses Python 3 standard library only.
- Harness reuse: `spec/formal/harness/common.sh`,
  `spec/formal/harness/anti_vacuity.py`, `spec/formal/harness/tlc.py` and
  `spec/formal/harness/trace_validator.py` are invoked directly; no harness
  helper or validator is copied into this module.

## Files

- `RolePipeline.tla` - the bounded state machine: `Claim`,
  `ClaimRefused`, `FinishDeliveryDone`, `FinishDeliveryRefusal`,
  `FinishDeliverySettled`, `ReconcileWait`, `Observe`, `ObserveIgnored`,
  `ImplementPass`, `BlockedStage0`, `SeatStart`, `SeatPass`, `SeatChanges`,
  `SeatFail`, `SeatBlocked`, `Settle`, `Expire`, `ResumeRework`,
  `ResumePlain`, `ResumeRefused`, `Complete`, `CloseTask`, `TaskRework`,
  `TaskReworkRefused`, `DecideRefused`, `Quiesce`.
- `module.json` - harness descriptor: configs, invariants, required actions,
  probes, ablation, invariant config template, and the single-line mutant
  matrix.
- `cfg/normal.cfg` - happy-path graph (`NormalNext`, 24 distinct states),
  `AllSafe`, deadlock checked.
- `cfg/reset.cfg` - full reset/recovery graph (`Next`, 238 distinct states):
  rework, exhaustion, resume, retry, cancellation, closed-requires-reopen,
  delivery reconcile and refusal. The harness Gate 1 `fault` slot points at
  this file; `module.json` also exposes it as `configs.reset`.
- `cfg/deadlock.cfg` - full graph with no invariant, only TLC's deadlock
  detector.
- `cfg/graph.cfg` - full graph dump for reachability probes and trace
  refinement (238 states, 1,927 edges, 1 initial state).
- `cfg/ablate.cfg` - ablation `StrictSeats = FALSE`; TLC must violate `AllSafe`
  with exit code 12.
- `cfg/probe_*.cfg` - thirteen BFS-minimal reachability probes (negated
  targets).
- `scripts/ci/verify_formal_rolepipeline.sh` - the standalone six-gate local
  runner (outside this directory).

## State variables and Go-to-TLA+ mapping

Fixed pipeline shape: stage 0 is `@dev` implement (writable, `Commit: true`,
`Verdict: false`); stage 1 is a parallel `review` stage with two read-only
seats, `r = @review` and `q = @qa` (`Commit: true, Verdict: true, ReadOnly:
true, Worktree: false`). `Normalize` always creates `VerifySeats` in
`ParallelRoles` order, so seat `r` is `VerifySeats[0]` and seat `q` is
`VerifySeats[1]`.

| TLA variable | Go source | Encoding |
| --- | --- | --- |
| `state` | `RolePipeline.State` | Exact `assistantwire` strings: `running`, `rework`, `pending_review`, `completed`, `needs_user`, `cancelled`. `ready` is never produced by `Normalize` and is omitted. |
| `cur` | `RolePipeline.Current` | `0` (implement) or `1` (parallel review). |
| `rounds` | `RolePipeline.ReworkRounds` | `0..2`; every rework entry adds one round. |
| `max_rounds` | `RolePipeline.MaxReworkRounds` | Starts at `MaxRounds = 1`. `PrepareResume` on an exhausted changes verdict raises it to `rounds = 2` (`RoundBound = 2`). |
| `produced` | `LastProducedHead(p)` | Accepted full commit SHA token: `none` before stage 0 passes, `a` after (all accepted full SHAs abstract to token `a`). |
| `locked` | `Stages[1].VerifySeats[*].Head` | The single head locked by `EnterParallelStage` / `LockParallelHead`; `none` when seats hold no locked head (`InitialSeats` before entry or after `reopenTaskRework`). Canonically `none` or equal to `produced`. |
| `seat_r`, `seat_q` | `Stages[1].VerifySeats[0/1].State` | Exact `assistantwire` strings: `pending`, `running`, `passed`, `changes`, `failed`. |
| `delivery` | `RolePipeline.Delivery` | `none` when `Delivery == nil`; otherwise the claim's `PriorState` (`running` or `rework`). |
| `claim_open` | `RolePipeline.Delivery != nil` | `1` while a claim is outstanding, `0` otherwise. The invariant keeps it at most one and equivalent to `delivery != none`; it exists so removing the single-claim guard is observable. |
| `closed_reason` | `RolePipeline.ClosedReason` | `none` when empty, `set` for any non-empty closed reason (`task_accepted`, `task_cancelled`, `task_closed`, `task_taken_over` collapse to `set`). |
| `sealed` | `State in {completed, cancelled}` | Terminal latch reached by `Complete` or `CloseTask`; `TaskRework` from `completed` clears it when the supervisor reopens the pipeline. A mutant transition out of a terminal state without clearing it violates `I8_TerminalTruth`. |

`ObserveSessions` classifications are modeled as a quantified input to
`EffectiveStateFor` over `ObservedToks` (`none`, `receipt_missing`,
`interrupted`, `usage_limit`, `needs_user`) and `FactToks` (representative
`TaskFacts` profiles). No last-observation value is stored in the document
projection; this matches production, where the projected effective state is
computed from the live session list on each call. The `Observe` and
`ObserveIgnored` actions are projection stutters that refine real
`ObserveSessions` calls.

### Action-to-Go mapping

| TLA action | Real Go declaration and condition |
| --- | --- |
| `Claim` | `ClaimDelivery` succeeds from an active stage 0 with no claim. |
| `ClaimRefused` | `ClaimDelivery` returns `ErrConflict` (already claimed or not delivering). |
| `FinishDeliveryDone` | `FinishDelivery` with no refusal: clears the claim and binds the delivered session; restores `PriorState` when `ReconcileDelivery` had parked the document in `needs_user`. |
| `FinishDeliveryRefusal` | `FinishDelivery` with a refusal error: calls `Decide(blocked)` and clears the claim, leaving `needs_user`. |
| `FinishDeliverySettled` | `FinishDelivery` on a cancelled/completed document: clears the claim, leaves the terminal state, and returns `ErrConflict`. |
| `ReconcileWait` | `ReconcileDelivery` after the five-minute claim timeout persists `needs_user` while keeping `Delivery`. |
| `Observe`, `ObserveIgnored` | `ObserveSessions` on a live (`ObservesLive`) or non-live pipeline; the projection does not change. |
| `ImplementPass` | `Decide` on stage 0 `done` with a full commit head: records the head, advances to stage 1, resets seats to `pending` and locks the head. |
| `BlockedStage0` | `Decide` on stage 0 `blocked`: appends a refused attempt and moves to `needs_user`. |
| `SeatStart` | `SeatStarted` / `ApplySeatStart` on a `pending` seat: moves it to `running`. |
| `SeatPass`, `SeatChanges` | `Decide` on stage 1 `done` with `SeatRole` and the exact locked commit: updates the seat, runs `settleParallel`, and may advance to `pending_review`, rework to stage 0, park in `needs_user`, or keep waiting. |
| `SeatFail` | `SeatFailed`: marks an outstanding seat `failed` and appends a refused attempt; does not settle. |
| `SeatBlocked` | `Decide` on stage 1 `blocked` for a seat: marks it `failed` and settles through `settleOrWait`. |
| `Settle` | `SettleSeats` when both seats are terminal; reduces once (one merged rework round, pass advance, or `needs_user`). |
| `Expire` | `ExpireSeats`: marks one overdue seat `failed` and settles when no seat remains outstanding. |
| `ResumeRework` | `PrepareResume` on `needs_user` when the current parallel verdict stage has a `changes` seat and the budget is exhausted: increments rounds and max rounds, returns to stage 0 in `rework`. |
| `ResumePlain` | `PrepareResume` non-exhausted branch: re-enters the current stage (`running`, or `rework` at stage 0 with rounds > 0); at stage 1 it resets seats to `pending` and relocks `produced`. |
| `ResumeRefused` | `PrepareResume` returns an error (not `needs_user`, or a delivery claim is outstanding). |
| `Complete` | `SyncTaskReviewDetailed(accepted)` on `pending_review` with `FinalPassed`: moves to `completed`. |
| `CloseTask` | `SyncTaskReviewDetailed` closing verdict (`cancelled`, `closed`, `taken_over`) or accepted on an unpassed/active pipeline: moves to `cancelled` with a closed reason, preserving `Delivery` if claimed. |
| `TaskRework` | `SyncTaskReviewDetailed(rework)` from `pending_review`, `needs_user`, `completed`, or an active read-only stage 1 with budget left: increments rounds, returns to stage 0 in `rework`; at stage 1 it resets seats to `pending` with no locked head, at stage 0 it preserves seats and locked head. |
| `TaskReworkRefused` | `SyncTaskReviewDetailed(rework)` with no change: outstanding claim, cancelled document, writable active stage 0, or exhausted budget. |
| `DecideRefused` | `Decide` returns `ErrInvalid` or `ErrConflict` (invalid kind/stage/head, terminal state, or outstanding claim) without changing the projection. |
| `Quiesce` | `CloseForTask` on `completed` or `cancelled` returns false and leaves the document unchanged. |

## Bounds and abstractions

The production package uses unbounded integer counters, full SHA strings, a
variable stage count (1-6), arbitrary seat role names and wall-clock timeout
deadlines. The bounded model fixes these finite bounds:

| Model item | Bound / abstraction |
| --- | --- |
| stages | Fixed two-stage pipeline (implement -> parallel review group); stage count bounds and validation are covered by `Normalize` tests, not this model. |
| seats | Fixed two read-only seats (`r`, `q`) and the 2-4 `ParallelRoles` quorum reduction. Three/four seat fan-out reduces by the same `settleParallel` rule and is exercised by Go tests. |
| rounds | `MaxRounds = 1`, `RoundBound = 2`: one ordinary rework round, one extra round granted by `PrepareResume` exhaustion. A further exhaustion at the bound has no modeled edge (documented truncation); production's `reworksMost = 10` cap sits on creation. |
| commit SHA | One accepted token `a`; accepted full 40/64-hex heads collapse to `a`. Wrong/short heads are `DecideRefused` stutters. |
| closed reason | `none` or `set`; every non-empty `assistantwire.RolePipelineClosed*` value maps to `set`. |
| delivery | Only stage 0 claims a delivery in the model. Production `DispatchStage` claims durable handoff for single-role stages and dispatches parallel stages through `ParallelDispatch` without a `Delivery`; the pure `ClaimDelivery` at a parallel stage is outside the modeled dispatch path. |
| timeout | `ExpireSeats` is abstracted to expiring one overdue outstanding seat per `Expire` action; the trace driver ensures at most one seat is overdue per call. Production expires all overdue seats in one call. |
| delivery timing | `ReconcileDelivery`'s five-minute wait is abstracted to the `ReconcileWait` action; exact wall-clock arithmetic is covered by Go tests. |
| attempts/reworks ledger | Ledger contents are not TLA state; the Go invariant checker asserts rework round sequencing, target stage 0, ledger length equal to rounds, and the 40-attempt projection cap. |
| observation | Effective-state observation results are quantified inputs, not stored state. |

## Safety invariants (`AllSafe`)

| Invariant | Meaning |
| --- | --- |
| `I1_StageBound` | The stage cursor stays in `0..1` and `state` stays in the closed stored-state set. |
| `I2_ReworkCap` | `0 <= rounds <= max_rounds`, `max_rounds` never falls below `MaxRounds`, and never exceeds `RoundBound`. |
| `I3_ReworkTarget` | Every `rework` state returns to the producing stage 0 with a positive round. |
| `I4_ParallelQuorum` | `pending_review` and `completed` have `cur = 1` and both seats `passed`; `completed` has `FinalPassed`. |
| `I5_LockedHeadFence` | The locked head is `none` or equals `produced`, and no seat may record `passed`/`changes` without a locked head. |
| `I6_DeliveryFence` | At most one outstanding claim; `delivery != none` iff `claim_open = 1`; a claim names `running`/`rework` and the document is in `PriorState`, `needs_user`, or `cancelled`; `completed` has no claim. |
| `I7_ObservesLiveFence` | `ObservesLive` holds exactly for active, unclaimed documents; when it does not hold, no observation/fact combination can project a live-only state (`receipt_missing`, `interrupted`, `usage_limit`), and every `EffectiveStateFor` result stays in the closed effective-state set. |
| `I8_TerminalTruth` | `completed` implies `FinalPassed`, no closed reason and no claim; `cancelled` has a closed reason; `sealed` holds iff the stored state is terminal. |

`AllSafe` is their conjunction. `cfg/ablate.cfg` sets `StrictSeats = FALSE`, so
`AllSeatsPassedFor` accepts one passed seat even when the sibling seat is failed
or requested changes. TLC must report `Error: Invariant AllSafe is violated.`
with exit code 12 (observed in Gate 3).

## Reachability probes

The shared harness computes the shortest witness over the exported graph,
parses TLC's counterexample, replays it, and requires the exact BFS minimum:

| Probe | Target milestone | BFS min |
| --- | --- | ---: |
| `Claimed` | stage 0 claiming a delivery | 1 |
| `ReconcileWaiting` | `needs_user` while the claim stays outstanding | 2 |
| `StageOneLocked` | stage 1 entered with `produced = locked = a` | 1 |
| `SeatRunning` | first seat started | 2 |
| `PendingReview` | quorum reached both seats passed | 3 |
| `Completed` | owner acceptance completed a passed pipeline | 4 |
| `ReworkRound` | both seats requested changes: one merged rework round | 3 |
| `BudgetExhausted` | changes at the round cap parks in `needs_user` | 5 |
| `ResumedRework` | `PrepareResume` grants the exhausted extra round | 6 |
| `BlockedNeedsUser` | blocked stage 0 receipt | 1 |
| `CancelledClosed` | task review closes with a reason | 1 |
| `TaskReworked` | supervisor rework resets seats and unlocks the head | 2 |
| `ExpiredSeat` | one seat timed out to `failed` | 3 |

## Single-line mutant matrix

Each mutant changes exactly one line of `RolePipeline.tla` (`old` occurs once,
one removed and one added line) and kills exactly its directed invariant
(8/8 killed, zero unintended kills):

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_cur_past_bound` | `ImplementPass` advances the cursor to 2 | `I1_StageBound` |
| `M2_rework_past_cap` | `settleParallel` allows rework at `rounds <= max_rounds` | `I2_ReworkCap` |
| `M3_rework_wrong_target` | a merged rework stays at stage 1 instead of returning to stage 0 | `I3_ReworkTarget` |
| `M4_quorum_single_seat` | quorum advances on one passed seat | `I4_ParallelQuorum` |
| `M5_locked_head_wrong` | stage advance locks an unrelated head token `"stale"` | `I5_LockedHeadFence` |
| `M6_claim_not_counted` | `Claim` leaves `claim_open` unchanged | `I6_DeliveryFence` |
| `M7_observes_live_ignores_claim` | `ObservesLive` drops the no-claim guard | `I7_ObservesLiveFence` |
| `M8_close_clears_reason` | `CloseTask` writes `closed_reason = "none"` | `I8_TerminalTruth` |

## Trace refinement

`server/internal/assistant/rolepipeline/formal_trace_test.go` drives the real
exported rolepipeline functions with no stubs or fakes for pipeline rules:

- `TestFormalTraceExport` runs seven deterministic targeted scenarios
  (`happy_claim_observe_complete`, `seat_changes_rework_budget_resume`,
  `blocked_resume_cancel`, `delivery_refusal_settled`,
  `parallel_fail_settle_expire`, `task_rework_completed_reopen`,
  `delivery_rework_restore`) plus eight bounded deterministic seeded walks
  (`random_00`..`random_07`, `math/rand` with fixed seeds
  `20261225 + seed`, 80 steps each). Together they exercise all 26 modeled
  actions and every stored state, seat state, delivery prior state, produced
  and locked head token, claim-open value, sealed latch and closed-reason
  bucket; the test fails closed if any modeled action or milestone is uncovered.
- Every step asserts the modeled invariants over the real document: stage and
  rework bounds, rework ledger sequencing, closed truth, seat/head fence,
  delivery claim fence, `ObservesLive`, and the `EffectiveState` matrix over ten
  representative `TaskFacts` profiles and five observed session values.
- When `PERSONA_ROLEPIPELINE_TRACE_DIR` is set, each scenario writes one
  `<scenario>.jsonl` file whose checkpoints project the real document onto
  `{state, cur, rounds, max_rounds, produced, locked, seat_r, seat_q, delivery,
  claim_open, closed_reason, sealed}`. When the variable is unset, nothing is
  written and the same checks run in memory. No `.jsonl` file is committed.
- The runner regenerates all 15 files (745 checkpoints) from current Go code
  into its temporary work directory, validates them against the fresh
  `graph.dot`, and then runs `--tamper-selftest`, which rejects all 8 tamper
  classes and accepts the 4 genuine append-stream checks.

`TestFormalTraceSeededExploration` re-runs the targeted and seeded drives in
memory without writing traces and asserts the same 100% action and milestone
coverage.

## Completed terminal absorption on cancelled review

`TestFormalTraceReproCompletedCancelledAbsorption` began as a repro pin for a
production defect and now guards the fixed behavior:

- `CloseForTask`, `Decide`, `PrepareResume` and `ClaimDelivery` treat a
  `completed` pipeline as terminal: `CloseForTask` returns false, `Decide` /
  `PrepareResume` return `ErrInvalid`, and `ClaimDelivery` returns `ErrConflict`.
- The `cancelled` verdict in `SyncTaskReviewWithRequest` routes through
  `CloseForTask`, so `SyncTaskReviewDetailed(completed, "cancelled", ...)`
  reports `changed = false` without mutating the document, keeps
  `State = completed` and an empty `ClosedReason`, and `EffectiveState` stays
  `completed`. `PlanTaskReview` likewise plans no next document and no refusal
  for `completed` plus `cancelled`.
- `TaskRework` from `completed` (supervisor rework reopening a completed
  pipeline) is a separate, intentional behavior and remains modeled (`TaskRework`
  from `completed`, scenario `task_rework_completed_reopen`).

This matches the model's terminal absorption: `CloseTask` is guarded out of
terminal states and `Quiesce` is a terminal no-op. The regression tests
`TestFormalTraceReproCompletedCancelledAbsorption` and
`TestCompletedPipelineTerminalAbsorptionOnCancelledReview` cover
`SyncTaskReviewDetailed`, `SyncTaskReviewWithRequest`, `SyncTaskReview` and
`PlanTaskReview`, plus rework reopening from `completed`.

## Running it

```sh
# Full local opt-in lane (needs JDK 17+/21 and Go; installs nothing):
/bin/bash scripts/ci/verify_formal_rolepipeline.sh

# Explicit tamper self-test invocation (also the default):
/bin/bash scripts/ci/verify_formal_rolepipeline.sh --tamper-selftest

# Use a preinstalled pinned jar (TLA2TOOLS_JAR wins over TLA_JAR):
TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_rolepipeline.sh

# Skip the mutant matrix while iterating (safe under concurrent runs):
SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_rolepipeline.sh
```

All TLC artifacts, logs and fresh traces live in a `mktemp -d` work directory
inside `TMPDIR` that is removed on exit; the runner registers every path with
the shared harness cleanup, kills and waits for background child process trees
on EXIT/INT/TERM before cleanup, and verifies the SHA-256 of the pinned
`tla2tools.jar` from `TLA2TOOLS_JAR`, `TLA_JAR`, the destination, or the shared
caches (`~/.cache/persona-formal/tla2tools.jar`,
`/tmp/tla-tools/tla2tools.jar`). Observed graph sizes on OpenJDK 21 / M1 Max:
`normal` 24 distinct states (111 generated); `reset` and `deadlock` 238 distinct
states (1,928 generated); graph 238 states / 1,927 edges / 1 initial state.

## Explicit non-goals

- Unbounded proofs, arbitrary stage counts, three/four seat groups, exact
  wall-clock timeout arithmetic, and full SHA bit-level hashing.
- DB/CAS retry loops, manager routing and device RPC effects, personal Agent
  turns, hot-swap role changes, REST route encoding, and task fact side-state
  beyond the effective-state projection.
- The completed-to-cancelled `SyncTaskReviewDetailed` edge: production now
  treats it as a terminal no-op (like `CloseTask`/`Quiesce` in the model); it is
  covered by Go regression tests, not a separate TLA transition.
- Hosted CI and Lean 4: this lane stays local opt-in and never edits
  `.github/workflows/*`; no Lean toolchain is required or installed.
