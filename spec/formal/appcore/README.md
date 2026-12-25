# SyncDriver — bounded TLA+ model of the persona-core sync driver

This directory is the Wave 3 D1 bounded TLA+ specification and real-code trace
refinement module for `native/app-core/crates/persona-core/src/sync` (issue #40625).
It models the socket lifecycle, generation fencing, reconnect backoff, link-drop
grace window, wake/suspend handling and phase debounce of the production
`SyncDriver` state machine.

The model is a specification and refinement harness, not a replacement for the
Rust tests. It reuses the shared L1 harness in `spec/formal/harness/` directly
(`common.sh`, `anti_vacuity.py`, `trace_validator.py`, `tlc.py`) without copying
any harness code. The JSONL traces are emitted by real calls to the production
`SyncDriver` API and checked against the TLC transition graph.

- Checker: TLC `tla2tools.jar` **v1.7.4** (official release), SHA-256
  `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88` on
  OpenJDK 21.0.13.1 (tested on an Apple M1 Max).
- Lane: local opt-in only, invoked by
  `bash scripts/ci/verify_formal_appcore.sh`. It is not wired into any hosted
  GitHub Actions workflow, adds no tier-core production file, commits no `.jar`
  or other binary, installs no tool, and uses Python 3 standard library only.

## Files

- `SyncDriver.tla` — the bounded state machine: `Connect`, `RenewCredential`,
  `Foreground`, `Background`, `WakePush`, `EnsureConnected`, `ReconnectNow`,
  `NetworkPathUp`, `NetworkPathDown`, `FrameHello`, `FrameBroadcast`,
  `FrameRestarting`, `FramePrivate`, `SocketHealth`, `SocketFailed`,
  `TickReconnect`, `TickGrace`, `TickPhase`, `TickSuspend`, plus the
  generation-bound `Quiesce` terminal.
- `module.json` — the harness descriptor: configs, invariants, required
  actions, probes, ablation, invariant config template and the single-line
  mutant matrix.
- `cfg/normal.cfg` — happy path (`NormalNext`, no socket failure), `AllSafe`,
  deadlock checked.
- `cfg/fault.cfg` — full graph (`Next`), `AllSafe`, deadlock checked.
- `cfg/deadlock.cfg` — full graph with no invariant, only TLC's deadlock
  detector.
- `cfg/graph.cfg` — full graph dump for independent reachability and trace
  refinement.
- `cfg/ablate_suspend.cfg` — ablation `StrictSuspend = FALSE`; TLC must violate
  `AllSafe`.
- `cfg/probe_*.cfg` — ten reachability probes (negated targets).
- `traces/*.jsonl` — 22 real Rust scenario traces (422 checkpoints), regenerated
  by the Rust integration test and compared byte for byte by the runner.

## State abstraction and bounds

The production driver uses unbounded `u64` generations, clocks and timer
deadlines, and `Vec` timers. The bounded model keeps the stateful protocol core
and fixes these finite bounds:

| Model item | Bound / abstraction |
| --- | --- |
| `MaxGen` | `2` — at most two socket generations (open or suspend increments) |
| `MaxSuspend` | `1` — at most one outstanding wake-suspend timer |
| `MaxBackoff` | `20` — backoff in abstract units of one second (`1, 2, 4, 8, 16, 20`) |
| `cfg` | `0` (none), `1` / `2` (hub fixed to 1, credential token) |
| cursor | stream token `a` / `b` and sequence `0..1`; `none` and an empty stream (`empty`) reset to `a` / `0` before the resume decision |
| timers | `reconnect`, `grace`, `phase_timer`, `suspend_timers` carry the ticket id/presence the invariants need; exact wall-clock deadlines and jitter samples are abstracted away |
| stale/early inputs | production ignores them and leaves state unchanged; the model has no edge and a trace records an empty action delta |

The cursor sequence is capped at `0..1` because the model checks the
resume/cursor fencing rules (`resumed` only with a matching cursor stream), while
the full replay-ordering and max-sequence behavior is covered by the Rust
fixture and property tests.

## Safety invariants (`AllSafe`)

| Invariant | Meaning |
| --- | --- |
| `I1_ReconnectFence` | a failed socket owns exactly one reconnect timer whose ticket is the current generation; no other socket state keeps one |
| `I2_GraceFence` | a grace timer exists exactly while a drop is inside its grace window, and its ticket names the drop origin generation |
| `I3_StalledConnected` | `stalled` is only set on a connected socket |
| `I4_SuspendedIdle` | a suspended driver holds no socket |
| `I5_ConnectedNotRejected` | a connected socket has cleared the rejected handshake flag |
| `I6_ShownMatchesPhase` | a non-online displayed phase equals the derived phase |
| `I7_PhaseTimerGate` | a pending phase timer exists exactly for the deferred online to non-online edge (and not after grace expiry) |
| `I8_ResumedNeedsCursor` | resumed replay requires a cursor unless a suspension keeps stale resume state |
| `I9_SuspendedBackground` | a suspended driver is backgrounded |
| `I10_DropOriginFence` | a drop's origin generation never exceeds the current generation |
| `I11_BackoffBound` | connecting backoff stays within `1..20` abstract seconds |

`AllSafe` is their conjunction. The ablation `StrictSuspend = FALSE` switches
off the suspended-open guard and must violate `AllSafe` (`I4_SuspendedIdle`).

## Reachability probes

The harness BFS-computes the shortest witness for each probe over the exported
graph, replays TLC's counterexample and requires exact BFS-minimal length:

| Probe | Target | BFS min |
| --- | --- | ---: |
| `Connected` | connected generation 1 with cursor `a` | 2 |
| `RejectedFailed` | failed generation 1 with `rejected` | 2 |
| `DropInGrace` | failed drop with restart in grace | 3 |
| `GraceOver` | drop grace window expired | 4 |
| `Suspended` | suspended backgrounded idle socket | 1 |
| `Resumed` | resumed cursor `a` at sequence 1 | 3 |
| `Stalled` | stalled connected socket | 3 |
| `PhaseShown` | shown connecting with no phase timer | 2 |
| `RestartNotice` | restart notice on a connected socket | 2 |
| `BackoffGrown` | backoff grown to 4 units | 4 |

## Single-line mutant matrix

Each mutant changes exactly one line of `SyncDriver.tla` and must kill exactly
its directed invariant (12/12 killed, zero unintended kills):

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_reconnect_wrong_generation` | failed socket schedules a reconnect ticket for `generation + 1` | `I1_ReconnectFence` |
| `M2_grace_wrong_origin` | created drop schedules a grace ticket for `new_origin + 1` | `I2_GraceFence` |
| `M3_stalled_while_disconnected` | health report is accepted on any socket state | `I3_StalledConnected` |
| `M4_suspended_opens_socket` | suspended-open guard is removed | `I4_SuspendedIdle` |
| `M5_rejected_not_cleared` | first frame keeps the prior rejected flag | `I5_ConnectedNotRejected` |
| `M6_phase_wrong_label` | waiting phase is displayed as connecting | `I6_ShownMatchesPhase` |
| `M7_phase_timer_not_deferred` | deferred phase update leaves no phase timer | `I7_PhaseTimerGate` |
| `M8_resumed_without_cursor` | hello marks resumed without matching the cursor stream | `I8_ResumedNeedsCursor` |
| `M9_suspend_without_background` | background suspend forgets the background flag | `I9_SuspendedBackground` |
| `M10_drop_origin_beyond_generation` | created drop origin is `generation + 1` | `I10_DropOriginFence` |
| `M11_backoff_overgrows` | backoff grows by 8 instead of doubling to the cap | `I11_BackoffBound` |
| `M12_empty_stream_resumes_without_cursor` | empty stream hello marks resumed only when the driver holds no cursor, modeling the pre-fix bug | `I8_ResumedNeedsCursor` |

## Trace refinement

`native/app-core/crates/persona-core/tests/sync_trace_refinement.rs` drives the
real production `persona_core::sync::SyncDriver` with no stubs or production
edits. It runs twelve targeted edge scenarios (reconnect, rejected handshake,
generation bumps, stale out-of-order frames, drop/grace/restart recovery,
suspend/wake, network loss and phase debounce, stalled reconnect, credential
renewal, cursor reset, empty-stream hello) and ten seeded randomized scripts,
asserting the real invariants after every step and requiring every modeled
action to be exercised. The empty-stream hello scenario covers both a fresh
cursor-less driver and an established cursor, and the bounded property test
checks that an empty stream behaves like an absent stream in every cursor state.

When `PERSONA_APPCORE_TRACE_DIR` is set to a directory, the test writes one
`<scenario>.jsonl` per scenario (a path ending in `.jsonl` appends all streams).
Unset, it writes nothing and still runs every self-check. Each checkpoint holds
a normalized projection over the closed TLA+ state vocabulary, so
`spec/formal/harness/trace_validator.py` advances an existential frontier over
the recorded actions and filters it by the exact observed state. The runner
validates the committed corpus with `--tamper-selftest` (all eight tamper
classes rejected, append splitting accepted), regenerates fresh traces from the
current Rust code, validates those and requires a byte-identical match.

## Running it

```sh
# Full local opt-in lane (needs JDK 17+/21 and cargo; installs nothing):
bash scripts/ci/verify_formal_appcore.sh

# Explicit tamper self-test invocation (also the default):
bash scripts/ci/verify_formal_appcore.sh --tamper-selftest

# Use a preinstalled pinned jar (TLA2TOOLS_JAR wins over TLA_JAR):
TLA2TOOLS_JAR=/path/to/tla2tools.jar bash scripts/ci/verify_formal_appcore.sh

# Skip the mutant matrix while iterating:
SKIP_MUTANTS=1 bash scripts/ci/verify_formal_appcore.sh
```

All TLC artifacts, logs and fresh traces live in a `mktemp -d` work directory
that is removed on exit, so the worktree stays clean. The runner looks for the
pinned jar in the harness cache (`~/.cache/persona-formal/tla2tools.jar` and
`/tmp/tla-tools/tla2tools.jar`) before fetching it and verifies its SHA-256;
no jar is ever committed. Observed graph sizes on OpenJDK 21 / M1 Max:
`normal` 1,538 distinct states (45,074 generated), `fault` and `deadlock` 4,514
distinct states (77,090 generated), graph 4,514 states / 77,089 edges / 1
initial state, each TLC run under two seconds with one worker.

## Explicit non-goals

- Unbounded proofs, exact wall-clock timer deadlines, jitter arithmetic and
  effect-list ordering (the Rust property and fixture tests cover those).
- Hosted CI: this lane stays local opt-in and never edits `.github/workflows/*`.
- Lean 4 proofs: no Lean toolchain is required or installed here.
