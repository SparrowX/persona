#!/usr/bin/env bash
# Local opt-in formal verification lane for persona-core SyncDriver (issue #40625).
#
# Runs the bounded TLA+ model (spec/formal/appcore) through the shared L1 harness:
# four anti-vacuity gates (base TLC runs, graph + reachability probes, ablation,
# single-line mutant matrix), committed real Rust JSONL trace refinement with the
# tamper self-test, and fresh Rust trace regeneration compared byte for byte.
#
# This lane is deliberately NOT wired into any hosted GitHub Actions workflow; it
# never installs Java or Rust and fails fast when JDK 17+ is absent. All TLC and
# trace artifacts live in a mktemp work directory removed on exit.
#
# Usage:
#   bash scripts/ci/verify_formal_appcore.sh [--tamper-selftest]
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar bash scripts/ci/verify_formal_appcore.sh
#   TLA_JAR=/path/to/tla2tools.jar bash scripts/ci/verify_formal_appcore.sh
#   SKIP_MUTANTS=1 bash scripts/ci/verify_formal_appcore.sh
#
# Environment: TLA2TOOLS_JAR (wins) or TLA_JAR, SKIP_MUTANTS.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
SPEC_DIR="$REPO_ROOT/spec/formal/appcore"
HARNESS_DIR="$REPO_ROOT/spec/formal/harness"
TMP_BASE="${TMPDIR:-/tmp}"

usage() {
  cat <<'USAGE'
Usage: bash scripts/ci/verify_formal_appcore.sh [--tamper-selftest|--no-tamper-selftest|--skip-mutants]

  --tamper-selftest     run the trace tamper / append-split self-test (default)
  --no-tamper-selftest  validate traces without the tamper self-test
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

say() { printf '\n== %s ==\n' "$*"; }
ok() { printf '  PASS %s\n' "$*"; }
fail() { printf '  FAIL %s\n' "$*" >&2; FAILURES+=("$*"); }

harness_install_cleanup_trap

say "SyncDriver formal suite (issue #40625, local opt-in)"
printf '  bash: %s\n' "$BASH_VERSION"
require_java

BUILD="$(mktemp -d "$TMP_BASE/persona-appcore-formal.XXXXXX")"
harness_register_cleanup_path "$BUILD"
LOGD="$BUILD/logs"
MODULE_DIR="$BUILD/module"
mkdir -p "$LOGD" "$MODULE_DIR"
harness_register_tlc_dir "$MODULE_DIR"
harness_register_tlc_dir "$BUILD"
cp "$SPEC_DIR/module.json" "$SPEC_DIR/SyncDriver.tla" "$MODULE_DIR/"
cp -R "$SPEC_DIR/cfg" "$SPEC_DIR/traces" "$MODULE_DIR/"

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

say "Gates 1-4: anti-vacuity (base runs, graph+probes, ablation, mutants)"
GATES="1,2,3,4"
if [ "${SKIP_MUTANTS:-0}" = "1" ]; then
  GATES="1,2,3"
  printf '  SKIP_MUTANTS=1 set; skipping the single-line mutant matrix\n'
fi
AV_RC=0
if [ -n "$JAR" ]; then
  python3 -I -B "$HARNESS_DIR/anti_vacuity.py" \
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

say "Gate 5: committed real Rust SyncDriver traces refine the graph + tamper rejection"
if [ -s "$BUILD/graph.dot" ] && [ -d "$SPEC_DIR/traces" ]; then
  TV_RC=0
  if [ "$TAMPER_SELFTEST" = "1" ]; then
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
      --trace-dir "$SPEC_DIR/traces" --tamper-selftest \
      --json "$BUILD/trace-report-committed.json" || TV_RC=$?
  else
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
      --trace-dir "$SPEC_DIR/traces" \
      --json "$BUILD/trace-report-committed.json" || TV_RC=$?
  fi
  if [ "$TV_RC" -ne 0 ]; then
    fail "committed Rust trace corpus failed refinement/tamper check"
  else
    ok "committed real-code corpus refines and tamper is rejected"
  fi
else
  fail "committed trace corpus or graph missing"
fi

say "Gate 6: regenerate real Rust traces from current code and match the corpus"
FRESH_TRACES="$BUILD/traces-fresh"
mkdir -p "$FRESH_TRACES"
if command -v cargo >/dev/null 2>&1; then
  CARGO_RC=0
  (
    cd "$REPO_ROOT"
    PERSONA_APPCORE_TRACE_DIR="$FRESH_TRACES" \
      cargo test --locked --manifest-path native/app-core/Cargo.toml -p persona-core \
      --test sync_trace_refinement
  ) >"$LOGD/cargo-trace.log" 2>&1 || CARGO_RC=$?
  if [ "$CARGO_RC" -ne 0 ]; then
    fail "sync_trace_refinement Rust test failed (cargo rc=$CARGO_RC)"
    tail -20 "$LOGD/cargo-trace.log" >&2 || true
  else
    FRESH_COUNT="$(find "$FRESH_TRACES" -name '*.jsonl' | wc -l | tr -d ' ')"
    COMMITTED_COUNT="$(find "$SPEC_DIR/traces" -name '*.jsonl' | wc -l | tr -d ' ')"
    if [ "$FRESH_COUNT" -lt 1 ] || [ "$FRESH_COUNT" -ne "$COMMITTED_COUNT" ]; then
      fail "expected $COMMITTED_COUNT regenerated trace files, found $FRESH_COUNT"
    else
      ok "regenerated $FRESH_COUNT real SyncDriver trace files from current Rust code"
      DIFF_RC=0
      diff -ru "$SPEC_DIR/traces" "$FRESH_TRACES" >"$LOGD/trace-corpus-diff.log" 2>&1 || DIFF_RC=$?
      if [ "$DIFF_RC" -ne 0 ]; then
        fail "committed trace corpus differs from fresh Rust output"
      else
        ok "fresh Rust traces match the committed corpus byte-for-byte"
      fi
      if [ -s "$BUILD/graph.dot" ]; then
        FV_RC=0
        if [ "$TAMPER_SELFTEST" = "1" ]; then
          python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
            --trace-dir "$FRESH_TRACES" --tamper-selftest \
            --json "$BUILD/trace-report-fresh.json" || FV_RC=$?
        else
          python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
            --trace-dir "$FRESH_TRACES" \
            --json "$BUILD/trace-report-fresh.json" || FV_RC=$?
        fi
        if [ "$FV_RC" -ne 0 ]; then
          fail "freshly generated Rust traces failed refinement/tamper check"
        else
          ok "fresh Rust traces refine the graph and tamper is rejected"
        fi
      else
        fail "graph.dot missing; fresh trace refinement did not run"
      fi
    fi
  fi
else
  fail "cargo not found; cannot regenerate real SyncDriver traces"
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
