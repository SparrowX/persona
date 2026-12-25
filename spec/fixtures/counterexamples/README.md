# Cross-client minimized counterexamples

These fixtures are minimized, deterministic model-based-testing counterexamples for the shared cross-client UX
invariants in [the UX review invariants](../../../docs/review/ux-invariants.md). Each file is a bounded random action
sequence that a deliberately buggy mutation of the reference model accepted, shrunk to a 1-minimal failing sequence by
the reusable MBT engine (`web/src/test/mbt-engine.ts`). Every real consumer replays the same minimized steps against
its production behavior and must fail closed.

The domain index is in [the shared behavior spec](../../README.md). This directory follows the JSON fixture
conventions of the other domains under `spec/fixtures/`: a small, explicit schema, synthetic values only, and a
consumer table naming every executable replay.

## Fixtures

| Fixture | Invariant | Mutation exercised | Minimal steps |
| --- | --- | --- | ---: |
| [u1-plan-permission-stale-revision-confirm.json](u1-plan-permission-stale-revision-confirm.json) | U1 | Confirmation kept across a preview revision change | 4 |
| [u1-plan-permission-unconfirmable-row-confirm.json](u1-plan-permission-unconfirmable-row-confirm.json) | U1 | Confirmation kept after the row stops being owner-confirmable | 4 |
| [u1-plan-permission-missing-revision-confirm.json](u1-plan-permission-missing-revision-confirm.json) | U1 | Confirmation kept across a missing or changed preview revision | 4 |

All three fixtures describe the same owner-visible race: the plan card shows an unverified row at revision `rev-1`, the
owner confirms it, the server's fresh preview changes before `permission-start` arrives, and the owner presses Start.
A buggy implementation that applies the earlier confirmation would start the unverified row at its requested mode.
The required outcome is `refused` for every fixture.

## JSON structure

Every file has `schema_version: 1` and these required fields:

| Field | Meaning |
| --- | --- |
| `schema_version` | Always `1`. |
| `fixture_id` | Unique kebab-case id, matching the file stem. |
| `domain` | Fixture domain: `plan-permissions`. |
| `invariant` | Shared UX invariant id: `U1` ("What you see is what you approve"). |
| `source_layer` | Layer the owner action sequence was recorded on: `web`. |
| `seed` | Explicit integer seed for the deterministic MBT PRNG that produced the original random trace. |
| `original_length` | Length of the original failing random trace before shrinking (always greater than the minimized length). |
| `minimized_steps` | The 1-minimal failing action sequence; removing any single step makes the buggy mutation pass. |
| `expected` | `outcome` (`refused` or `accepted`), `mutation` (the buggy model behavior the sequence exposes), and `violation` (the U1 rule that must hold). |
| `description` | Optional English summary of the scenario. |

The minimized steps use this action vocabulary:

| Action | Fields | Meaning |
| --- | --- | --- |
| `preview` | `rows`, `ready_count`, `blocked_count` | The client receives the initial plan permission preview and resets any prior confirmation. |
| `confirm` | `index` | The owner confirms the row at `index` on the currently displayed preview. |
| `server_refresh` | `rows`, `ready_count`, `blocked_count` | The server's fresh preview changes while the client still displays the earlier preview. |
| `start` | none | The client submits its displayed preview and recorded confirmation to `permission-start`. |

A row carries the same fields as `TaskPermissionPreview` in
[the plan permissions wire schema](../../../schema/wire/plan-permissions.schema.json): `requested`, `effective`,
`source`, `reason`, `unverified_cause`, `owner_confirmable`, `revision`, `allowed_modes`, `machine`, `workspace`,
`launcher`, `host`, and `agent`. `ready_count` is the number of rows with an empty `reason`; `blocked_count` is the
number of rows with a non-empty `reason`.

## Deterministic provenance and minimality

The fixtures are not hand-edited examples. The provenance generator in
`web/src/lib/mbt-counterexample-fixtures.test.ts` derives every U1 row payload from the recorded `seed` alone using a
closed deterministic vocabulary: the seed selects the failure class (stale revision, missing revision, or a row that
stops being owner-confirmable) and a seeded PRNG picks the synthetic target values. The generator never reads the
committed `preview`, `confirm`, `server_refresh`, or `start` payloads. For each file, the MBT engine runs the buggy
mutation model built from that generated vocabulary with the recorded `seed` for `original_length` steps, observes the
deterministic violation, and shrinks the failing action sequence with `minimizeCounterexample` (ddmin plus the
1-minimal single-element pass). The provenance test then asserts strict deep equality between the independently
generated and shrunk minimal sequence (every step and row payload) and the committed `minimized_steps`, and that
removing any single step no longer fails. A negative self-check mutates committed row payloads and requires that
provenance assertion to fail closed.

Both this provenance test and the zero-dependency validator `scripts/test/test_counterexample_fixtures.py` mirror
`permconfirm.samePreviewSlice`: they compare every security-relevant `TaskPermissionPreview` wire field that
`samePreviewSlice` compares (`requested`, `effective`, `source`, `reason`, `revision`, `allowed_modes`, `machine`,
`role_id`, `role`, `workspace`, `launcher`, `host`, `agent`, and `model`), drop the derived `owner_confirmable` and
`unverified_cause` notes, treat empty `allowed_modes` as no modes, and normalize `source` only when
`permconfirm.ownerConfirms` holds for the submitted and fresh rows: the submitted row carries
`source: "owner_confirmed"`, the fresh row still satisfies `OwnerConfirmable`, and both rows have the same
`revision`. In every other case `source` is compared strictly, so a reverse change (`launcher` to
`owner_confirmed`), an unrelated source change, a fresh row that is no longer owner-confirmable, or a changed
revision is detected as preview drift and fails closed; a refresh that keeps `revision` while changing
`allowed_modes` or `effective` is likewise detected as preview drift and fails closed. Owner confirmability
mirrors `permconfirm.OwnerConfirmable`, including the `proto.NodeAbs` workspace rule: a POSIX path starting
with `/`, a Windows drive path of one ASCII letter followed by `:` and `\` or `/`, or a UNC path starting with
`\\` whose server (before the first `\` or `/`) is non-empty and neither `.` nor `..` and whose share (between
that separator and the next `\`, `/`, or end) is non-empty and neither `.` nor `..`. The validator also checks the
schema, row fields, counts, provenance fields, 1-minimality against the recorded mutation, and that every consumer
path named below exists.

## Consumers

Each fixture is loaded from this directory and replayed by both a Web client suite and a Go server suite:

| Consumer | Path | Replay |
| --- | --- | --- |
| Go permission confirmation (server fail-closed) | `server/internal/assistant/task/permconfirm/counterexample_replay_test.go` | `cd server && go test -race -count=3 -run TestCounterexampleReplay ./internal/assistant/task/permconfirm/...` |
| Web plan card (client drops stale confirmation after recheck) | `web/src/views/assistant/CounterexampleReplay.test.tsx` | `cd web && npx vitest run src/views/assistant/CounterexampleReplay.test.tsx` |
| Web provenance and serializer replay | `web/src/lib/mbt-counterexample-fixtures.test.ts` | `cd web && npx vitest run src/lib/mbt-counterexample-fixtures.test.ts` |
| Fixture schema and consumer validator | `scripts/test/test_counterexample_fixtures.py` | `python3 scripts/test/test_counterexample_fixtures.py -v` |

### Go replay

The Go test decodes every `plan-permissions` fixture in this directory. It tracks the client's displayed preview, the
server's fresh preview, and the revision the owner confirmed. On `start` it marks the displayed rows the client
believes are confirmed with `permconfirm.MarkOwnerConfirmed`, then calls `permconfirm.CheckConfirmedReview` with the
fresh preview. Every fixture must be refused with a `permission_preview_changed` conflict whose fresh review matches
the refreshed rows. The test also submits the confirmed snapshot directly to prove the server refuses an explicitly
marked stale preview.

### Web replay

The Web test renders the real `PlanCard` component from `web/src/views/assistant/Tasks.tsx` with the initial preview.
It clicks the owner confirmation control, then presses Start; the mocked start rejects with the
`permission_preview_changed` conflict and the card rechecks the fresh preview. The test asserts that the first start
request carried the stale preview, that the card rechecks exactly once without issuing a second start, and that the
stale confirmation is cleared from the UI (`data-plan-permission-confirmed` is gone; an unconfirmable row loses its
confirmation button).

## Adding a fixture

Generate the sequence with the shared MBT engine from a fixed integer seed, shrink it to a 1-minimal failing trace,
record the original trace length, and add a consumer row above. Keep values synthetic, keep the README and JSON in
English, and run the validator and both consumer suites.
