#!/usr/bin/env bash
# End-to-end smoke test for the L1 TLA+ harness under stock /bin/bash 3.2.
#
# Runs Gates 1-4 (anti_vacuity.py) plus JSONL trace refinement and the
# unconditional tamper self-test against the tiny LockGate spec.
#
# Every run creates its own temporary build directory with mktemp -d, copies
# the module inputs into it, and removes it on exit, so concurrent runs never
# share build state, TLC states/ or *_TTrace_* artifacts, or the CDS cache.
#
# Usage:
#   /bin/bash spec/formal/harness/selftest/run_selftest.sh [--tamper-selftest|--no-tamper-selftest]
#
# Environment:
#   TLA2TOOLS_JAR   optional path to a SHA-256-pinned tla2tools.jar
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HARNESS_DIR="$(cd "$HERE/.." && pwd)"
TMP_BASE="${TMPDIR:-/tmp}"

usage() {
  printf 'Usage: /bin/bash %s [--tamper-selftest|--no-tamper-selftest]\n' "$0"
}

TAMPER_SELFTEST=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tamper-selftest) TAMPER_SELFTEST=1 ;;
    --no-tamper-selftest) TAMPER_SELFTEST=0 ;;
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

# shellcheck source=../common.sh
. "$HARNESS_DIR/common.sh"

START_EPOCH="$(date +%s)"
FAILURES=()

say() { printf '\n== %s ==\n' "$*"; }
ok()   { printf '  PASS %s\n' "$*"; }
fail() { printf '  FAIL %s\n' "$*" >&2; FAILURES+=("$*"); }

# Preserve the exact exit status and clean every registered TLC/temp artifact.
harness_install_cleanup_trap

say "LockGate harness smoke test (Bash 3.2-compatible)"
printf '  bash: %s\n' "$BASH_VERSION"
require_java

BUILD="$(mktemp -d "$TMP_BASE/persona-harness-selftest.XXXXXX")"
harness_register_cleanup_path "$BUILD"
LOGD="$BUILD/logs"
MODULE_DIR="$BUILD/module"
mkdir -p "$LOGD" "$MODULE_DIR"
harness_register_tlc_dir "$MODULE_DIR"
cp "$HERE/module.json" "$HERE/LockGate.tla" "$MODULE_DIR/"
cp -R "$HERE/cfg" "$HERE/traces" "$MODULE_DIR/"

ensure_tla2tools "$BUILD/tla2tools.jar" >/dev/null
JAR="${HARNESS_TLA2TOOLS_JAR:-}"
if [ -z "$JAR" ] || [ ! -f "$JAR" ]; then
  fail "ensure_tla2tools did not resolve a usable jar"
  JAR=""
else
  printf '  jar: %s\n' "$JAR"
  printf '  sha256: %s\n' "$(sha256_of "$JAR")"
fi

say "Gates 1-4: anti-vacuity (base runs, graph+probes, ablation, mutants)"
# Opt into a per-run dynamic CDS archive inside BUILD: the first TLC run creates
# it and the remaining short runs reuse it without sharing state across runs.
export PERSONA_FORMAL_TLC_CDS="$BUILD/tlc-classes.jsa"
AV_RC=0
if [ -n "$JAR" ]; then
  python3 -I -B "$HARNESS_DIR/anti_vacuity.py" \
    --module "$MODULE_DIR/module.json" \
    --jar "$JAR" \
    --build-dir "$BUILD" \
    --json "$BUILD/anti-vacuity.json" || AV_RC=$?
else
  AV_RC=1
fi
if [ "$AV_RC" -eq 0 ]; then
  ok "all four anti-vacuity gates green"
else
  fail "anti-vacuity gates failed (rc=$AV_RC)"
fi

say "Gate 5: JSONL trace refinement and tamper self-test"
if [ -s "$BUILD/graph.dot" ]; then
  TV_RC=0
  if [ "$TAMPER_SELFTEST" = "1" ]; then
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
      --trace-dir "$HERE/traces" --tamper-selftest \
      --json "$BUILD/trace-report.json" || TV_RC=$?
  else
    python3 -I -B "$HARNESS_DIR/trace_validator.py" "$BUILD/graph.dot" \
      --trace-dir "$HERE/traces" \
      --json "$BUILD/trace-report.json" || TV_RC=$?
  fi
  if [ "$TV_RC" -eq 0 ]; then
    ok "valid traces refine the graph and every enabled self-test passed"
  else
    fail "trace refinement or tamper self-test failed (rc=$TV_RC)"
  fi
else
  fail "graph.dot missing; trace refinement and tamper self-test did not run"
fi

say "Summary"
printf '  elapsed: %ss\n' "$(( $(date +%s) - START_EPOCH ))"
if [ "${#FAILURES[@]}" -gt 0 ]; then
  printf '\nSELFTEST FAILED (%d):\n' "${#FAILURES[@]}" >&2
  for item in "${FAILURES[@]}"; do
    printf '  - %s\n' "$item" >&2
  done
  exit 1
fi
printf '\nALL GATES GREEN\n'
