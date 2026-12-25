# L1 formal verification harness (TLA+ anti-vacuity + JSONL trace refinement)

Shared, zero-dependency base for bounded TLA+ models under `spec/formal/`. It provides the C1
four-gate anti-vacuity harness and the C2 JSONL trace-refinement validator for issue #40625 and is
the common layer for these Wave 3 modules:

| Wave 3 module | Scope | Harness reuse |
| --- | --- | --- |
| D1 SyncDriver | sync-driver transition model | all four gates and trace refinement |
| D2 rolepipeline/supervision | role pipeline and supervisor state machine | all four gates and trace refinement |
| D3 transcript/extmgr | transcript and extension-manager state | all four gates and trace refinement |
| D4 UX FSMs | cross-client UX finite-state machines | all four gates and trace refinement |

The harness is local opt-in. It adds no hosted CI workflow changes, commits no `.jar` or other
binary, installs no tool, uses Python 3 standard library only, adds no Lean 4 files, and changes no
production code. Every gate fails closed.

## Files

| File | Role |
| --- | --- |
| `spec/formal/harness/common.sh` | Stock macOS Bash 3.2-compatible helpers: `require_java`, `ensure_tla2tools`, cleanup registry, and EXIT/INT/TERM trap |
| `spec/formal/harness/tlc.py` | TLC runner and strict output classifier |
| `spec/formal/harness/anti_vacuity.py` | Four-gate anti-vacuity runner (C1), graph parser, probe verifier, and mutant matrix |
| `spec/formal/harness/trace_validator.py` | Multi-stream JSONL trace refinement and unconditional tamper self-test (C2) |
| `spec/formal/harness/selftest/module.json` | Module descriptor for the live `LockGate` smoke test |
| `spec/formal/harness/selftest/LockGate.tla` | Tiny two-state bounded protocol used by the smoke test |
| `spec/formal/harness/selftest/run_selftest.sh` | End-to-end live selftest (Gates 1-4 plus trace refinement and tamper checks) |
| `spec/formal/harness/tests/test_harness.py` | Java-free `unittest` suite for the classifier, gates, and validator |

## Four anti-vacuity gates (C1)

`spec/formal/harness/anti_vacuity.py` runs four independent gates over a module descriptor:

| Gate | Requirement | Fail-closed behavior |
| --- | --- | --- |
| 1. Base TLC runs | `normal`, `fault`, and `deadlock` configs all return status `ok` with `distinct > 0` | Any invariant violation, deadlock, syntax/runtime error, timeout, missing config, missing state count, or zero distinct states fails |
| 2. State graph and probes | Independently parse the TLC DOT graph, require required actions and reachability, BFS each probe target, parse the TLC witness, replay it on the graph, and require exact BFS-minimal length | Empty witness, replay miss, wrong landing state, wrong invariant name, unreachable target, missing probe, or `len(witness) != bfs_min` fails |
| 3. Ablation | The weakened constant/invariant config must report an explicit `invariant_violated` naming the expected invariant | Syntax/parse errors, `ok`, deadlock, wrong invariant name, or missing ablation fails |
| 4. Single-line mutant matrix | Each mutant must change exactly one line, kill its directed target invariant, and kill no unrelated invariant | Multi-line or duplicate anchors, absent targets, survived targets, unintended kills, syntax/runtime errors, deadlocks, or timeouts fail |

Gate 2 replays every TLC probe witness over the parsed graph. It never trusts TLC's verdict alone:
an empty witness, a replay that cannot cross legal edges, a replay that misses the target, or a
witness whose length differs from the BFS minimum all fail closed. The graph parser accepts both
multi-variable `/\ var = value` state lines and TLC's bare single-variable leading assignment
(`state = "idle"`), while ignoring non-assignment and continuation lines. Initial states are
recognized only from the node's `style` attribute tokens (for example `style=filled`,
`style="filled"`, or `style="filled,rounded"`), never from `label` or `tooltip` text. Nested
collections compare recursively with booleans and integers kept distinct at every depth; TLA sets
use the immutable `TlaSet` container so `{TRUE, 1}` keeps both elements, and quoted commas split
only at the top level.

Gate 4 verifies the exact single-line diff before running TLC: the `old` anchor has no newline and
occurs exactly once, `old` and `new` differ, the mutated source has the same line count, exactly
one line differs, and the unified diff has one removed and one added line. Mutants are written to
isolated copies under `build/mutants/<id>/`; the canonical spec is never modified.

## TLC classification

`spec/formal/harness/tlc.py` classifies every run into one of four statuses:

| Status | Meaning | Counted as a kill? |
| --- | --- | --- |
| `ok` | Exit 0 and TLC printed `Model checking completed. No error has been found.` | No |
| `invariant_violated` | TLC explicitly printed `Error: Invariant <Name> is violated.`, with a non-empty unique name, and a non-zero exit | Yes, only for that exact invariant name |
| `deadlock` | TLC explicitly printed `Error: Deadlock reached.` and exited non-zero | No |
| `syntax_or_runtime_error` | Parse/semantic errors, configuration errors, JVM failures, timeouts, contradictory output, or anything unrecognized | Never |

Explicit parse/runtime error markers take priority over any invariant-looking text, and success
requires both the success line and exit 0 with no error lines. A syntax or parse error can therefore
never be counted as a mutant kill or an ablation witness. Observed TLC 1.7.4 exit codes are 0 for
success, 11 for deadlock, 12 for invariant violation, and 150/151 for parse/config errors, but the
classifier decides from the explicit output text and requires matching exit codes.

## JSONL trace refinement (C2)

`spec/formal/harness/trace_validator.py` checks JSONL traces against the exported state graph. Each
line is one checkpoint:

```json
{"scenario":"lock_release","seq":0,"actions":[],"state":{"gate":"open","holder":0}}
{"scenario":"lock_release","seq":1,"actions":["Acquire"],"state":{"gate":"locked","holder":1}}
```

Rules:

- A file may hold several recorder streams appended together. A new stream starts at `seq == 0` or
  on a scenario change.
- Each stream must have integer `seq` values exactly `0..N-1`, one scenario, and at least one row.
- An empty file is rejected. Non-object JSON lines and malformed JSON are rejected.
- The validator starts an existential frontier at every initial graph node, advances it over each
  checkpoint's `actions`, and filters it by observed `state` fields. Absent (or `null`) fields are
  wildcards; an observed field absent from a graph node rejects the checkpoint.
- Every action delta must cross legal edges in the exported graph, and every checkpoint must match a
  reached node, so an illegal initial action, skipped transition, or forged state is rejected.

`--tamper-selftest` runs every tamper class unconditionally, even when a fixture is short or missing
(a missing fixture fails the class instead of skipping it):

| Tamper class | Mutation |
| --- | --- |
| illegal initial action | Valid modeled action that has no edge from any initial node; fails closed when every modeled action is enabled from an initial state |
| skipped transition | Clears the action delta of a checkpoint whose observed state changed and cannot match any node reached by staying in the previous state; fails closed when no such checkpoint exists |
| forged state | Replaces a state field with a value absent from the graph |
| unknown action | Uses an action name absent from the graph |
| seq gap | Sets the last `seq` past the contiguous `0..N-1` run |
| interleaved scenarios | Three contiguous `seq` values `0, 1, 2` mixing two scenarios in one stream, hitting the mixed-scenario rejection |
| empty file | Validates an empty record list |
| tampered second append segment | Appends a second stream with an unknown initial action |

The self-test also proves that genuine single traces, same-scenario repeated appends, and
multi-scenario appends are accepted. `tlc.run_tlc` resolves `--jar` and the optional CDS archive
against the caller's current directory before running Java under the module working directory, so a
relative `--jar` path works when `--module` lives in another directory.

## Shell helper API (`common.sh`)

`spec/formal/harness/common.sh` is sourceable under `set -euo pipefail` on stock macOS
`/bin/bash 3.2.57`. It uses guarded empty-array expansions and no Bash 4+ features or BSD-incompatible
`mktemp` templates.

```bash
. "$HARNESS_DIR/common.sh"
harness_register_tlc_dir "$MODULE_DIR"
harness_install_cleanup_trap
require_java
ensure_tla2tools "$BUILD/tla2tools.jar" >/dev/null
JAR="$HARNESS_TLA2TOOLS_JAR"
```

- `require_java` requires JDK 17+ (OpenJDK 21 tested). Missing `java`, a failing `java -version`,
  an empty major version, a non-numeric major version, or major below 17 all fail closed with exit 1.
  It never installs Java.
- `ensure_tla2tools` resolves `tla2tools.jar` v1.7.4 with pinned SHA-256
  `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`. It checks an explicit
  `TLA2TOOLS_JAR` override (which must match the pinned digest), the destination path, and shared
  caches; otherwise it downloads to a temporary file, verifies SHA-256, and only then performs an
  atomic `mv` into place. Any mismatch fails closed.
- `harness_register_tlc_dir`, `harness_register_cleanup_path`, and idempotent `harness_cleanup`
  remove TLC `states/`, `*_TTrace_*.tla`, and `*_TTrace_*.bin` artifacts plus registered temporary
  paths. `harness_install_cleanup_trap` installs EXIT, INT, and TERM traps that preserve the exact
  exit status (130 for INT, 143 for TERM).

## Plugging in a Wave 3 module

Each Wave 3 module lives in `spec/formal/<module>/` and supplies only its model, configs, traces,
and descriptor. No Python is copied:

1. Add `<Spec>.tla`, `cfg/{normal,fault,deadlock,graph,ablate,probe_<Name>}.cfg`, and
   `traces/*.jsonl`.
2. Add `module.json` matching the shape of `spec/formal/harness/selftest/module.json`:

| Key | Required | Meaning |
| --- | --- | --- |
| `name` | yes | Module display name |
| `spec` | yes | Path to the `.tla` file, relative to `module.json` |
| `configs` | yes | `normal`, `fault`, `deadlock`, and `graph` config paths |
| `invariants` | yes | Invariant names checked one by one in Gate 4 |
| `required_actions` | optional | Action names that must have edges in the graph |
| `probes` | yes | List of `{name, cfg, invariant, target}`; `target` is a partial state object |
| `ablation` | yes | `{cfg, expect_invariant}` for Gate 3 |
| `invariant_cfg` | yes for Gate 4 | Config template containing `{invariant}` |
| `mutants` | yes for Gate 4 | List of `{id, old, new, target}` single-line mutations |
| `traces` | metadata | Trace files used by the module runner |
| `workers`, `timeout`, `java_args` | optional | TLC execution settings |

3. Add a thin `run.sh` that mirrors `spec/formal/harness/selftest/run_selftest.sh`: source
   `common.sh`, register the module directory and cleanup trap, call `require_java` and
   `ensure_tla2tools`, then run:

```bash
python3 -I -B "$HARNESS_DIR/anti_vacuity.py" \
  --module "$HERE/module.json" --jar "$JAR" --build-dir "$BUILD" \
  --json "$BUILD/anti-vacuity.json"
python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
  --trace-dir "$HERE/traces" --tamper-selftest --json "$BUILD/trace-report.json"
```

Module-specific source anchors and real-code trace generators stay in the module itself. The
harness supplies the shared gates and refinement only. Existing repository conventions live in
`server/internal/upgrade/spec/README.md`, `server/internal/node/agentexec/agy/turnfsm/tla/README.md`,
and `apple/verify/composer-hold/README.md`.

## Running the harness selftest

```bash
/bin/bash -n spec/formal/harness/common.sh spec/formal/harness/selftest/run_selftest.sh
python3 -m unittest discover -s spec/formal/harness/tests -v
/bin/bash spec/formal/harness/selftest/run_selftest.sh --tamper-selftest
/bin/bash spec/formal/harness/selftest/run_selftest.sh --no-tamper-selftest
```

Both selftest modes must finish with `ALL GATES GREEN` under stock `/bin/bash 3.2.57` on OpenJDK 21
in under 15 seconds. `--tamper-selftest` runs every tamper class unconditionally and prints an explicit
`[PASS]` line for every one, including `seq gap` and the mixed-scenario rejection for interleaved
scenarios. LockGate's Gate 4 runs both `I1_Exclusive` and `I2_OpenFree`: M1 kills only `I1_Exclusive`
and M2 kills only `I2_OpenFree`, proving directed kills and zero unintended kills live. Each run uses
its own `mktemp -d` work directory, copies the module inputs into it, keeps the JVM
class-data-sharing archive (`PERSONA_FORMAL_TLC_CDS`, a local cache only) inside that directory, and
removes the whole directory on exit, so concurrent runs share no build state, TLC `states/`,
`*_TTrace_*` artifacts, or CDS cache.

## Local opt-in rules

- Zero new or modified hosted CI workflow files; run these commands locally on the exact head.
- JDK 17+ (OpenJDK 21 tested) is required and never auto-installed; `tla2tools.jar` is pinned by
  SHA-256 and never committed.
- Python 3 standard library only; no third-party test framework or dependency.
- Formal sources stay outside production builds and add no Lean 4 toolchain requirement.
- Failures fail closed: classifier ambiguity, empty or non-minimal witnesses, syntax errors in
  mutants or ablation, and every tamper class are failures, never silent skips.
