#!/usr/bin/env bash
# Local opt-in formal verification lane for rolepipeline (issue #40625).
#
# Runs the bounded TLA+ model (spec/formal/rolepipeline) through the shared L1
# harness: four anti-vacuity gates (base TLC runs, state graph + BFS-minimal
# reachability probes, ablation, single-line mutant matrix), fresh real-code Go
# JSONL trace generation and refinement inside the fresh state graph, and the
# unconditional tamper self-test (8/8 classes rejected).
#
# This lane is deliberately NOT wired into any hosted GitHub Actions workflow;
# it never installs Java or Go and fails fast when JDK 17+ or Go is absent. All
# TLC and trace artifacts live in a mktemp work directory removed on exit.
#
# Usage:
#   /bin/bash scripts/ci/verify_formal_rolepipeline.sh [--tamper-selftest]
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_rolepipeline.sh
#   TLA_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_rolepipeline.sh
#   SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_rolepipeline.sh
#
# Environment: TLA2TOOLS_JAR (wins) or TLA_JAR, SKIP_MUTANTS.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
SPEC_DIR="$REPO_ROOT/spec/formal/rolepipeline"
HARNESS_DIR="$REPO_ROOT/spec/formal/harness"
TMP_BASE="${TMPDIR:-/tmp}"

usage() {
  cat <<'USAGE'
Usage: /bin/bash scripts/ci/verify_formal_rolepipeline.sh [--tamper-selftest|--no-tamper-selftest|--skip-mutants]

  --tamper-selftest     run the trace tamper / append-split self-test (default)
  --no-tamper-selftest  validate fresh traces without the tamper self-test
  --skip-mutants        skip Gate 4 (also enabled by SKIP_MUTANTS=1)

Environment:
  TLA2TOOLS_JAR   path to the SHA-256-pinned tla2tools.jar (wins over TLA_JAR)
  TLA_JAR         alias for TLA2TOOLS_JAR when TLA2TOOLS_JAR is unset
  SKIP_MUTANTS=1  skip the single-line mutant matrix
USAGE
}

TAMPER_SELFTEST=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tamper-selftest) TAMPER_SELFTEST=1 ;;
    --no-tamper-selftest) TAMPER_SELFTEST=0 ;;
    --skip-mutants) SKIP_MUTANTS=1 ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'unknown argument: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

# Honor both TLA2TOOLS_JAR and the shorter TLA_JAR alias; explicit TLA2TOOLS_JAR wins.
if [ -z "${TLA2TOOLS_JAR:-}" ] && [ -n "${TLA_JAR:-}" ]; then
  TLA2TOOLS_JAR="$TLA_JAR"
  export TLA2TOOLS_JAR
fi

# shellcheck source=../../spec/formal/harness/common.sh
. "$HARNESS_DIR/common.sh"

START_EPOCH="$(date +%s)"
FAILURES=()
CHILD_PIDS=""

say() { printf '\n== %s ==\n' "$*"; }
ok() { printf '  PASS %s\n' "$*"; }
fail() { printf '  FAIL %s\n' "$*" >&2; FAILURES+=("$*"); }

kill_tree() {
  local pid="$1" kids kid
  if command -v pgrep >/dev/null 2>&1; then
    kids="$(pgrep -P "$pid" 2>/dev/null || true)"
    for kid in $kids; do
      kill_tree "$kid"
    done
  fi
  kill -TERM "$pid" 2>/dev/null || true
}

cleanup_children() {
  local pid
  for pid in $CHILD_PIDS; do
    kill_tree "$pid"
  done
  for pid in $CHILD_PIDS; do
    wait "$pid" 2>/dev/null || true
  done
  CHILD_PIDS=""
}

run_tracked() {
  "$@" &
  local pid="$!"
  CHILD_PIDS="${CHILD_PIDS:+$CHILD_PIDS }$pid"
  local rc=0
  wait "$pid" || rc=$?
  local kept="" item
  for item in $CHILD_PIDS; do
    if [ "$item" != "$pid" ]; then
      kept="$kept $item"
    fi
  done
  CHILD_PIDS="${kept# }"
  return "$rc"
}

cleanup_and_exit() {
  local rc="$?"
  trap - EXIT
  trap - INT
  trap - TERM
  cleanup_children || true
  harness_cleanup || true
  exit "$rc"
}
trap cleanup_and_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

say "RolePipeline formal suite (issue #40625, local opt-in)"
printf '  bash: %s\n' "$BASH_VERSION"
require_java
if ! command -v go >/dev/null 2>&1; then
  fail "go not found; the real-code trace refinement gate needs the Go toolchain"
fi

BUILD="$(mktemp -d "$TMP_BASE/persona-rolepipeline-formal.XXXXXX")"
harness_register_cleanup_path "$BUILD"
LOGD="$BUILD/logs"
MODULE_DIR="$BUILD/module"
mkdir -p "$LOGD" "$MODULE_DIR"
harness_register_tlc_dir "$MODULE_DIR"
harness_register_tlc_dir "$BUILD"
cp "$SPEC_DIR/module.json" "$SPEC_DIR/RolePipeline.tla" "$MODULE_DIR/"
cp -R "$SPEC_DIR/cfg" "$MODULE_DIR/"

JAR_RC=0
ensure_tla2tools "$BUILD/tla2tools.jar" >/dev/null || JAR_RC=$?
JAR="${HARNESS_TLA2TOOLS_JAR:-}"
if [ "$JAR_RC" -ne 0 ]; then
  fail "cannot obtain the pinned tla2tools.jar (rc=$JAR_RC)"
  JAR=""
elif [ -z "$JAR" ] || [ ! -f "$JAR" ]; then
  fail "ensure_tla2tools did not resolve a usable jar"
  JAR=""
else
  JAR_HASH="$(sha256_of "$JAR")"
  printf '  jar: %s\n  sha256: %s\n' "$JAR" "$JAR_HASH"
fi

# Per-run class-data-sharing cache inside BUILD; the JVM creates it on the first
# TLC run and the remaining short runs reuse it without sharing state across runs.
export PERSONA_FORMAL_TLC_CDS="$BUILD/tlc-classes.jsa"

say "Gates 1-4: anti-vacuity (normal/reset/deadlock, graph+probes, ablation, mutants)"
GATES="1,2,3,4"
if [ "${SKIP_MUTANTS:-0}" = "1" ]; then
  GATES="1,2,3"
  printf '  SKIP_MUTANTS=1 set; skipping the single-line mutant matrix\n'
fi
printf '  base configs: normal, reset (harness fault slot), deadlock\n'
AV_RC=0
if [ -n "$JAR" ]; then
  run_tracked python3 -I -B "$HARNESS_DIR/anti_vacuity.py" \
    --module "$MODULE_DIR/module.json" \
    --jar "$JAR" \
    --build-dir "$BUILD" \
    --gates "$GATES" \
    --json "$BUILD/anti-vacuity.json" || AV_RC=$?
else
  AV_RC=1
fi
if [ "$AV_RC" -eq 0 ]; then
  ok "all requested anti-vacuity gates green ($GATES)"
else
  fail "anti-vacuity gates failed (rc=$AV_RC)"
fi

# Check the structured anti-vacuity report fail-closed: every requested gate
# green, the ablation violation is TLC's exact rc=12 for AllSafe, and (unless
# skipped) every mutant has single_line_diff=True and kills exactly its target.
if [ "$AV_RC" -eq 0 ] && [ -s "$BUILD/anti-vacuity.json" ]; then
  EXPECT_MUTANTS=1
  if [ "${SKIP_MUTANTS:-0}" = "1" ]; then
    EXPECT_MUTANTS=0
  fi
  SUM_RC=0
  python3 -I -B - "$BUILD/anti-vacuity.json" "$EXPECT_MUTANTS" <<'PY' || SUM_RC=$?
import json
import sys

report = json.load(open(sys.argv[1], encoding="utf-8"))
expect_mutants = sys.argv[2] == "1"
gates = report.get("gates", {})
problems = []
if not report.get("ok"):
    problems.append("report.ok is not true")
g1 = gates.get("gate1", {})
checks1 = {c["name"]: c for c in g1.get("checks", [])}
for name in ("normal", "fault", "deadlock"):
    c = checks1.get(name)
    if not c or not c.get("ok") or not c.get("distinct_ok"):
        problems.append(f"gate1 {name} not green")
    else:
        print(f"  gate1 {name}: generated={c.get('generated')} distinct={c.get('distinct')} rc={c.get('returncode')}")
g2 = gates.get("gate2", {})
graph = next((c for c in g2.get("checks", []) if c.get("name") == "graph"), None)
probes = [c for c in g2.get("checks", []) if c.get("name", "").startswith("probe ")]
if not graph or not graph.get("ok"):
    problems.append("gate2 graph not green")
else:
    print(f"  gate2 graph: states={graph.get('states')} edges={graph.get('edges')} initial={graph.get('initial')}")
if not probes or any(not p.get("ok") for p in probes):
    problems.append("gate2 probes not all green")
else:
    print(f"  gate2 probes: {len(probes)}/{len(probes)} BFS-minimal witnesses verified")
g3 = gates.get("gate3", {})
checks3 = g3.get("checks", [])
if len(checks3) != 1 or not checks3[0].get("ok"):
    problems.append("gate3 ablation not green")
else:
    c = checks3[0]
    print(f"  gate3 ablation: invariant={c.get('invariant')} rc={c.get('returncode')}")
    if c.get("invariant") != "AllSafe" or c.get("returncode") != 12:
        problems.append(f"gate3 ablation expected AllSafe rc=12, got {c.get('invariant')} rc={c.get('returncode')}")
if expect_mutants:
    g4 = gates.get("gate4", {})
    mutants = g4.get("mutants", [])
    if not mutants or any(not m.get("ok") for m in mutants):
        problems.append("gate4 mutants not all green")
    elif any(not m.get("single_line_diff") for m in mutants):
        problems.append("gate4 mutant without single_line_diff=True")
    else:
        killed = sum(1 for m in mutants if len(m.get("actual_kills", [])) == 1)
        print(f"  gate4 mutants: {killed}/{len(mutants)} killed exactly their target (single_line_diff=True)")
if problems:
    for item in problems:
        print(f"FAIL: {item}", file=sys.stderr)
    sys.exit(1)
PY
  if [ "$SUM_RC" -eq 0 ]; then
    ok "anti-vacuity report checks passed"
  else
    fail "anti-vacuity report checks failed (rc=$SUM_RC)"
  fi
fi

say "Gate 5: fresh real-code Go traces refine the graph"
FRESH_TRACES="$BUILD/traces-fresh"
mkdir -p "$FRESH_TRACES"
EXPECTED_TRACES=15
if command -v go >/dev/null 2>&1; then
  GO_RC=0
  (
    cd "$REPO_ROOT/server"
    PERSONA_ROLEPIPELINE_TRACE_DIR="$FRESH_TRACES" \
      go test -count=1 ./internal/assistant/rolepipeline -run '^TestFormalTraceExport$'
  ) >"$LOGD/go-trace.log" 2>&1 &
  GO_PID="$!"
  CHILD_PIDS="${CHILD_PIDS:+$CHILD_PIDS }$GO_PID"
  wait "$GO_PID" || GO_RC=$?
  kept=""
  for item in $CHILD_PIDS; do
    if [ "$item" != "$GO_PID" ]; then
      kept="$kept $item"
    fi
  done
  CHILD_PIDS="${kept# }"
  if [ "$GO_RC" -ne 0 ]; then
    fail "TestFormalTraceExport failed (go rc=$GO_RC)"
    tail -20 "$LOGD/go-trace.log" >&2 || true
  else
    FRESH_COUNT="$(find "$FRESH_TRACES" -name '*.jsonl' | wc -l | tr -d ' ')"
    if [ "$FRESH_COUNT" -lt "$EXPECTED_TRACES" ]; then
      fail "expected at least $EXPECTED_TRACES fresh Go trace files, found $FRESH_COUNT"
    else
      ok "regenerated $FRESH_COUNT real rolepipeline trace files from current Go code"
      FV_RC=0
      if [ -s "$BUILD/graph.dot" ]; then
        run_tracked python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
          --trace-dir "$FRESH_TRACES" \
          --json "$BUILD/trace-report-fresh.json" || FV_RC=$?
      else
        FV_RC=1
      fi
      if [ "$FV_RC" -ne 0 ]; then
        fail "fresh Go traces failed refinement against the TLC graph (rc=$FV_RC)"
      else
        CP_RC=0
        python3 -I -B - "$BUILD/trace-report-fresh.json" <<'PY' || CP_RC=$?
import json
import sys

report = json.load(open(sys.argv[1], encoding="utf-8"))
traces = report.get("traces", {})
bad = [p for p, row in traces.items() if not row.get("ok")]
checkpoints = sum(row.get("checkpoints", 0) for row in traces.values())
print(f"  fresh traces: files={len(traces)} checkpoints={checkpoints} rejected={len(bad)}")
if bad:
    sys.exit(1)
PY
        if [ "$CP_RC" -eq 0 ]; then
          ok "fresh real-code traces refine the exported graph"
        else
          fail "fresh trace report check failed"
        fi
      fi
    fi
  fi
else
  fail "go not found; cannot regenerate rolepipeline traces"
fi

say "Gate 6: tamper / append-split self-test rejects all 8 tamper classes"
if [ "$TAMPER_SELFTEST" = "1" ]; then
  if [ -s "$BUILD/graph.dot" ] && [ -d "$FRESH_TRACES" ]; then
    TV_RC=0
    run_tracked python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
      --trace-dir "$FRESH_TRACES" --tamper-selftest \
      --json "$BUILD/trace-report-tamper.json" || TV_RC=$?
    if [ "$TV_RC" -ne 0 ]; then
      fail "tamper self-test failed (rc=$TV_RC)"
    else
      TAMP_RC=0
      python3 -I -B - "$BUILD/trace-report-tamper.json" <<'PY' || TAMP_RC=$?
import json
import sys

report = json.load(open(sys.argv[1], encoding="utf-8"))
selftest = report.get("selftest", {})
tamper = selftest.get("tamper", [])
acceptance = selftest.get("acceptance", [])
rejected = [row.get("class") for row in tamper if row.get("passed")]
accepted = [row.get("class") for row in acceptance if row.get("passed")]
print(f"  tamper self-test: rejected={len(rejected)}/{len(tamper)} acceptance={len(accepted)}/{len(acceptance)}")
for row in tamper:
    print(f"  {'PASS' if row.get('passed') else 'FAIL'} tamper rejected: {row.get('class')}")
if len(tamper) != 8 or len(rejected) != 8:
    print(f"FAIL: expected 8/8 tamper classes rejected, got {len(rejected)}/{len(tamper)}", file=sys.stderr)
    sys.exit(1)
if len(acceptance) != 4 or len(accepted) != 4:
    print(f"FAIL: expected 4/4 acceptance checks, got {len(accepted)}/{len(acceptance)}", file=sys.stderr)
    sys.exit(1)
PY
      if [ "$TAMP_RC" -eq 0 ]; then
        ok "all 8 tamper classes rejected and valid append streams accepted"
      else
        fail "tamper self-test report check failed (rc=$TAMP_RC)"
      fi
    fi
  else
    fail "graph.dot or fresh traces missing; tamper self-test did not run"
  fi
else
  printf '  --no-tamper-selftest set; skipping Gate 6\n'
fi

say "Summary"
TOTAL_DT=$(( $(date +%s) - START_EPOCH ))
printf '  total %ss\n' "$TOTAL_DT"
if [ "${#FAILURES[@]}" -gt 0 ]; then
  printf '\nSUITE FAILED (%d gate(s)):\n' "${#FAILURES[@]}" >&2
  for item in "${FAILURES[@]}"; do
    printf '  - %s\n' "$item" >&2
  done
  exit 1
fi
printf '\nALL GATES GREEN\n'
