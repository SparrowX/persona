# D4 UX state machines — bounded TLA+ models and real TypeScript trace refinement

This directory holds the Wave 3 D4 bounded TLA+ models for the Web UX state machines of
`docs/review/ux-invariants.md` (issue #40625):

| Model | Invariant | Production source |
| --- | --- | --- |
| `spec/formal/ux/chat-scroll/ChatScrollU4.tla` | **U4 [P1] History scroll, send and undo** | `web/src/lib/chat-scroll-fsm.ts` and the scroll mode transitions in `web/src/views/shell/chat/ChatView.tsx` |
| `spec/formal/ux/approval-wait/ApprovalWaitU2.tla` | **U2 [P0] Native approval cards and terminal screen cards are mutually exclusive** | `web/src/lib/approval-wait.ts` |

Both modules reuse the shared L1 harness under `spec/formal/harness/` directly: no Python or shell helper
is copied. The harness supplies the four anti-vacuity gates (`spec/formal/harness/anti_vacuity.py`), the
strict TLC runner (`spec/formal/harness/tlc.py`), the JSONL trace validator and tamper self-test
(`spec/formal/harness/trace_validator.py`), and the Bash 3.2 helpers (`spec/formal/harness/common.sh`).

The lane is a standalone local opt-in runner: `scripts/ci/verify_formal_ux.sh` is not an option of
`scripts/ci/verify_dual_track.sh` and is not wired into any hosted GitHub Actions workflow. It commits no
`.jar` or image, changes no production TypeScript, and changes no file outside `spec/formal/ux/`,
`web/src/lib/ux-formal-trace.test.ts`, and `scripts/ci/verify_formal_ux.sh`.

## Files

- `spec/formal/ux/chat-scroll/ChatScrollU4.tla` — scroll modes, scroll-anchor preservation, user-scroll
  override, layout pin, automatic older-history paging and scrollbar track-press classification.
- `spec/formal/ux/chat-scroll/module.json` — descriptor for the shared harness.
- `spec/formal/ux/chat-scroll/cfg/` — `normal.cfg`, `reset.cfg`, `deadlock.cfg`, `graph.cfg`,
  `ablate.cfg`, and one `probe_<Name>.cfg` per reachability probe.
- `spec/formal/ux/approval-wait/ApprovalWaitU2.tla` — pending/settled card lifecycle, one-to-one step
  assignment, scope fencing, finished-call pinning and denial-result classification.
- `spec/formal/ux/approval-wait/module.json` — descriptor for the shared harness.
- `spec/formal/ux/approval-wait/cfg/` — `normal.cfg`, `reset.cfg`, `deadlock.cfg`, `graph.cfg`,
  `ablate.cfg`, and one `probe_<Name>.cfg` per reachability probe.
- `web/src/lib/ux-formal-trace.test.ts` — real-code JSONL trace emitter. It drives the production
  functions with deterministic targeted scenarios and a seeded Mulberry32 PRNG (no `Math.random`, no
  stubs, no production edits) and writes traces only when `PERSONA_UX_TRACE_DIR` is set.
- `scripts/ci/verify_formal_ux.sh` — local opt-in runner for both modules: Gates 1–4, real TypeScript
  trace export, trace refinement and `--tamper-selftest`.

## ChatScrollU4

### State abstraction and invariants

The bounded state has `mode` in `following`, `reading`, `jumping_to_end`, `landing_target` and
`disclosure_anchored`; a bounded `scrollTop` in `{0, 1, 2}` (top, middle, end); anchor, landing, reader
ownership and pinning flags; the last layout-pin and auto-load modes; and the last pointer press
classification (`pressOnView`, `pressInGutter`, `trackPressed`, `dragging`). `Strict = TRUE` models the
current guards; `Strict = FALSE` is the ablation.

| Invariant | Meaning |
| --- | --- |
| `I1_LayoutPinOnlyFollowing` | `canPinEndInLayout` allows a layout pin only in `following` |
| `I2_AutoLoadOnlyWhenAllowed` | `canAutoLoadEarlier` never fires during `jumping_to_end` or `disclosure_anchored` |
| `I3_ReadingNeverAtEnd` | reading is away from the end and never jumps to the end on content arrival |
| `I4_UserScrollNeverStolen` | a reader scroll up never leaves the viewport in `following` |
| `I5_TrackPressSafety` | `isScrollbarTrackPress` requires both the view target and gutter geometry, and a drag starts only from a track press |

### Probes, ablation and mutants

Gate 2 probes cover every modeled mode and action family: `Reading` (BFS min 1), `LandingTarget` (1),
`DisclosureAnchor` (1), `JumpingToEnd` (1), `LayoutPinned` (1), `AutoLoaded` (2) and `DragLeftEnd` (2).
The full graph is 240 states / 2452 edges / 1 initial state.

`cfg/ablate.cfg` sets `Strict = FALSE`, which lets a layout pin fire outside `following`; TLC must
violate `AllSafe` and does. Gate 4 runs six single-line mutants, each killing exactly its directed
invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_pin_outside_following` | allow a layout pin in `landing_target` | `I1_LayoutPinOnlyFollowing` |
| `M2_autoload_during_jump` | drop the `jumping_to_end` guard from `CanAutoLoadEarlier` | `I2_AutoLoadOnlyWhenAllowed` |
| `M3_content_pins_in_reading` | content arrival snaps to the end outside `following` | `I3_ReadingNeverAtEnd` |
| `M4_scroll_up_stays_following` | `UserScrollUp` stays in `following` | `I4_UserScrollNeverStolen` |
| `M5_track_press_ignores_target` | `IsTrackPress` drops the view target check | `I5_TrackPressSafety` |
| `M6_drag_without_track_press` | `PointerDown` starts dragging unconditionally | `I5_TrackPressSafety` |

## ApprovalWaitU2

### State abstraction and invariants

The bounded model has one permission card, two identical tool steps (`old` and `new`), a card lifecycle
state (`pending`, `approved`, `denied`, `expired`, `superseded`), a scope (`in_scope`, `other_session`,
`other_machine`), a card kind (`command_only`, `id_old`, `id_new`), call-finished flags, the assigned
step and waiting flags, an `everSettled` marker, and the normalized result-classification input and
denial result. `Strict = TRUE` models the current scope guard; `Strict = FALSE` is the ablation.

| Invariant | Meaning |
| --- | --- |
| `I1_AssignmentSafety` | a finished call never shows waiting and one card lights at most one step |
| `I2_ScopeFenced` | an out-of-scope card claims no step and lights no step |
| `I3_SettledNeverResurrects` | a settled card never returns to `pending` and is never waiting |
| `I4_DenialInputValid` | `resultIsApprovalDenied` fires only from the structured outcome or an error prefix |

### Probes, ablation and mutants

Gate 2 probes cover the assignment, scope, settlement, pinning and denial states: `CommandWaiting`
(BFS min 1), `IdOldWaiting` (2), `OutOfScope` (1), `Settled` (1), `FinishedPinned` (2) and
`DeniedOutcome` (1). The full graph is 1152 states / 23076 edges / 1 initial state.

`cfg/ablate.cfg` sets `Strict = FALSE`, which removes the scope fence; TLC must violate `AllSafe` and
does. Gate 4 runs five single-line mutants, each killing exactly its directed invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_finished_call_waits` | `RecomputeCore` drops the `~newFinished` guard | `I1_AssignmentSafety` |
| `M2_drop_scope_fence` | `InScope` is always true | `I2_ScopeFenced` |
| `M3_both_steps_wait` | `waitingNew` also accepts the `old` step | `I1_AssignmentSafety` |
| `M4_reconnect_resurrects` | `Reconnect` resets the card to `pending` | `I3_SettledNeverResurrects` |
| `M5_denial_on_success` | `IsDenied` also matches a successful result quoting the prefix | `I4_DenialInputValid` |

## Real TypeScript JSONL trace refinement

`web/src/lib/ux-formal-trace.test.ts` imports the production functions from `web/src/lib/chat-scroll-fsm.ts`
(`canPinEndInLayout`, `canAutoLoadEarlier`, `decideToEndStrategy`, `isScrollbarTrackPress`,
`createScrollWriterState`, `writeScrollTop`) and `web/src/lib/approval-wait.ts`
(`assignAwaitingSteps`, `candidatesFromToolSteps`, `commandFromToolInput`, `interactionAwaitsCall`,
`resolveAwaitingCall`, `resultIsApprovalDenied`). The exact production boundary is:

- **ChatScrollU4:** 5 of the 14 modeled actions invoke exported functions from `web/src/lib/chat-scroll-fsm.ts`
  directly: `ContentArrives` and `LayoutPin` call `canPinEndInLayout` and `writeScrollTop`; `StartJumpToEnd`
  calls `decideToEndStrategy`; `AutoLoadEarlier` calls `canAutoLoadEarlier`; and `PointerDown` calls
  `isScrollbarTrackPress` (`createScrollWriterState` builds the test writer environment). The remaining 9 of
  14 mode transitions (`UserScrollUp`, `RepinNearEnd`, `FinishJump`, `LandTarget`, `ReleaseLanding`,
  `AnchorDisclosure`, `ClearDisclosureAnchor`, `TrackDragLeavesEnd`, `Reset`) mirror the scroll-mode logic
  in `web/src/views/shell/chat/ChatView.tsx` inside the trace harness; they do not call production code.
  Trace refinement therefore exercises the exported guard and scroll-writer helpers directly and models the
  other transitions from `ChatView.tsx`.
- **ApprovalWaitU2:** `Assign`, `Recompute` and `Reconnect` call `candidatesFromToolSteps`,
  `assignAwaitingSteps` and `resolveAwaitingCall`; `ClassifyResult` calls `resultIsApprovalDenied`; the
  direct self-checks also exercise `commandFromToolInput` and `interactionAwaitsCall`. The scope, card-kind,
  finish, settle and reset transitions mirror `ApprovalWaitU2.tla` and cross-check the production assignment
  helpers where representable.

It runs:

- targeted scenarios for every modeled mode, action and edge case;
- seeded randomized scenarios using a local Mulberry32 PRNG (seeds 40625–40630 for scroll, 40625–40629
  for approval-wait);
- deterministic self-checks of the production helpers that run even when `PERSONA_UX_TRACE_DIR` is unset.

With `PERSONA_UX_TRACE_DIR` set, the test writes one JSONL stream per scenario under
`chat-scroll/` and `approval-wait/` in that directory. Without it, the test writes no files. The runner
regenerates traces from the current TypeScript on every run and validates each model's directory against
its fresh `graph.dot` with `spec/formal/harness/trace_validator.py --tamper-selftest`, which rejects all
eight tamper classes (illegal initial action, skipped transition, forged state, unknown action, seq gap,
interleaved scenarios, empty file and tampered second append segment).

## Running it

```sh
# Full local opt-in lane (JDK 17+/21 required; never installs Java):
/bin/bash scripts/ci/verify_formal_ux.sh

# Use a preinstalled pinned tla2tools.jar (TLA2TOOLS_JAR wins over TLA_JAR):
TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_ux.sh
TLA_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_ux.sh

# Skip the mutant matrix while iterating:
SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_ux.sh

# Run the real TypeScript trace test alone (writes nothing when the env var is unset):
cd web && npx vitest run src/lib/ux-formal-trace.test.ts
```

The runner creates its own temporary work directory, copies the module inputs there, terminates any
tracked background child processes first and then removes all TLC `states/`, `*_TTrace_*` and trace
outputs on exit, so the worktree stays clean.

## Explicit non-goals

- Unbounded proofs, React rendering internals, layout pixel arithmetic and DOM event plumbing are
  covered by the Web tests, not this bounded model.
- The model covers the cross-client U2/U4 guards anchored above, not every card kind or every chat
  surface (for example other clients and server projections).
- Lean 4 remains deferred; this lane is L1 bounded TLA+ plus trace refinement only.
- Hosted CI: the lane stays local opt-in and never edits `.github/workflows/*`.
