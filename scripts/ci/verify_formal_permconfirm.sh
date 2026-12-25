#!/usr/bin/env bash
# Local opt-in formal verification lane for permconfirm U1 (issue #40625).
#
# Runs the bounded TLA+ model + TLC gates + independent graph probe check +
# ablation + mutant kill matrix + real Go JSONL trace refinement with a tamper
# self-test. This is deliberately NOT wired into any hosted GitHub Actions
# workflow; it never installs Java and fails fast when JDK 17+/21 is absent.
#
# Usage:
#   bash scripts/ci/verify_formal_permconfirm.sh [--tamper-selftest]
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar bash scripts/ci/verify_formal_permconfirm.sh
#   SKIP_MUTANTS=1 bash scripts/ci/verify_formal_permconfirm.sh
#
# Environment mirrors the upgrade formal lane: TLA2TOOLS_JAR, SKIP_MUTANTS.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
SPEC_DIR="$REPO_ROOT/spec/formal/permconfirm"
BUILD="$SPEC_DIR/build"
LOGD="$BUILD/logs"
PROBE_LOGD="$BUILD/probe-logs"

TAMPER_SELFTEST=1
while [[ $# -gt 0 ]]; do
  case "$1" in
    --tamper-selftest) TAMPER_SELFTEST=1 ;;
    --no-tamper-selftest) TAMPER_SELFTEST=0 ;;
    --skip-mutants) SKIP_MUTANTS=1 ;;
    -h|--help)
      sed -n '2,17p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      exit 2
      ;;
  esac
  shift
done

mkdir -p "$BUILD" "$LOGD" "$PROBE_LOGD"

# tla2tools 1.7.4 official release jar, pinned by SHA-256. Not v1.8.0: upstream
# publishes that release again with other contents under the same tag.
JAR_VERSION="1.7.4"
JAR_URL="https://github.com/tlaplus/tlaplus/releases/download/v${JAR_VERSION}/tla2tools.jar"
JAR_SHA256="936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"

START_EPOCH="$(date +%s)"
FAILURES=()
STAGE_TIMES=()

say() { printf '\n\033[1m== %s ==\033[0m\n' "$*"; }
ok()   { printf '  PASS %s\n' "$*"; }
bad()  { printf '  FAIL %s\n' "$*" >&2; FAILURES+=("$*"); }

stage() {
  local name="$1"; shift
  local t0 t1 rc=0
  t0="$(date +%s)"
  "$@" || rc=$?
  t1="$(date +%s)"
  STAGE_TIMES+=("$name:$((t1 - t0))s")
  return $rc
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

jar_matches() {
  [[ -f "$1" ]] && [[ "$(sha256_of "$1")" == "$JAR_SHA256" ]]
}

resolve_jar() {
  local jar="${TLA2TOOLS_JAR:-}"
  if [[ -n "$jar" && -f "$jar" ]]; then
    echo "$jar"; return 0
  fi
  local candidate
  for candidate in "$BUILD/tla2tools.jar" /tmp/tla-tools/tla2tools.jar; do
    if jar_matches "$candidate"; then
      echo "$candidate"; return 0
    fi
  done
  local dest="$BUILD/tla2tools.jar"
  printf '\n== Fetching pinned tla2tools v%s ==\n' "$JAR_VERSION" >&2
  curl -fsSL --retry 3 -o "$dest.tmp" "$JAR_URL" || { rm -f "$dest.tmp"; return 1; }
  if ! jar_matches "$dest.tmp"; then
    rm -f "$dest.tmp"
    printf '  jar SHA-256 mismatch against %s\n' "$JAR_SHA256" >&2
    return 1
  fi
  mv "$dest.tmp" "$dest"
  echo "$dest"
}

require_java() {
  if ! command -v java >/dev/null 2>&1; then
    bad "java not found (JDK 17+/21 required; this lane never installs Java)"
    return 1
  fi
  local first major
  first="$(java -version 2>&1 | head -1 || true)"
  major="$(java -version 2>&1 | awk -F[\".] '/version/ {print $2; exit}' || true)"
  case "$major" in
    ''|*[!0-9]*)
      bad "cannot parse Java major version from '$first' (JDK 17+/21 required; this lane never installs Java)"
      return 1
      ;;
  esac
  if [[ "$major" -lt 17 ]]; then
    bad "Java major $major is too old; JDK 17+/21 required"
    return 1
  fi
  ok "java $first"
}

run_tlc() {
  local logf="$1"; shift
  local cfg="$1"; shift
  ( cd "$SPEC_DIR" && java -jar "$JAR" -config "$cfg" "$@" PermConfirmU1.tla ) \
      >"$logf" 2>&1
}

distinct_states() {
  grep -oE '[0-9]+ distinct states found' "$1" | tail -1 | grep -oE '^[0-9]+' || echo "?"
}
generated_states() {
  grep -oE '[0-9]+ states generated' "$1" | tail -1 | grep -oE '^[0-9]+' || echo "?"
}

cleanup_tlc_artifacts() {
  rm -f "$SPEC_DIR"/PermConfirmU1_TTrace_*.tla "$SPEC_DIR"/PermConfirmU1_TTrace_*.bin
  rm -rf "$SPEC_DIR/states"
}

# Idempotent cleanup runs on every exit and signal, preserving the exit code.
on_exit() {
  local rc="$?"
  cleanup_tlc_artifacts || true
  exit "$rc"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

###############################################################################
say "PermConfirmU1 formal suite (issue #40625, local opt-in)"
if ! require_java; then
  printf '\nSUITE FAILED: JDK 17+/21 is required\n' >&2
  exit 1
fi
JAR="$(resolve_jar)" || { printf 'cannot obtain tla2tools.jar\n' >&2; exit 2; }
JAR_HASH="$(sha256_of "$JAR")"
printf '  jar: %s\n  sha256: %s\n' "$JAR" "$JAR_HASH"
if [[ "$JAR_HASH" != "$JAR_SHA256" && -z "${TLA2TOOLS_JAR:-}" ]]; then
  bad "jar checksum does not match pinned v${JAR_VERSION}"
fi
if [[ "$JAR_HASH" != "$JAR_SHA256" ]]; then
  printf '  note: using externally provided jar (TLA2TOOLS_JAR); checksum %s is not the pinned one\n' "$JAR_HASH"
fi

###############################################################################
say "Gate 0: production source anchors still resolve"
set +e
python3 -I "$SPEC_DIR/tools/anchor_check.py" --json "$BUILD/anchor-report.json" \
    2>&1 | tee "$LOGD/anchor-check.log"
AC_RC=${PIPESTATUS[0]}
set -e
if [[ $AC_RC -ne 0 ]]; then bad "source-anchor drift: update the model and anchors.tsv"; else ok "all modeled facts resolve to their Go declarations"; fi

###############################################################################
say "Gate 1: base TLC runs (normal / fault / deadlock)"
run_base_gate() {
  local name="$1" cfg="$2"
  local logf="$LOGD/${name}.log"
  local t0 rc
  t0="$(date +%s)"
  set +e
  run_tlc "$logf" "$cfg"
  rc=$?
  set -e
  local dt=$(( $(date +%s) - t0 ))
  local gen dist
  gen="$(generated_states "$logf")"; dist="$(distinct_states "$logf")"
  printf '  %-9s rc=%-3s %2ss generated=%s distinct=%s\n' "$name" "$rc" "$dt" "$gen" "$dist"
  if [[ $rc -ne 0 ]] || ! grep -q "No error has been found" "$logf"; then
    bad "$name: expected rc=0 and no errors (see $logf)"
    tail -20 "$logf" >&2 || true
  else
    ok "$name: 0 errors, 0 deadlocks"
  fi
}
stage "normal"   run_base_gate normal   cfg/normal.cfg
stage "fault"    run_base_gate fault    cfg/fault.cfg
stage "deadlock" run_base_gate deadlock cfg/deadlock.cfg

###############################################################################
say "Gate 2: full graph + required actions + reachability probes"
GRAPH_DOT="$BUILD/graph.dot"
GRAPH_LOG="$LOGD/graph.log"
set +e
run_tlc "$GRAPH_LOG" cfg/graph.cfg -dump dot,actionlabels "$GRAPH_DOT"
GRAPH_RC=$?
set -e
if [[ $GRAPH_RC -ne 0 || ! -s "$GRAPH_DOT" ]]; then
  bad "graph DOT generation failed (see $GRAPH_LOG)"
else
  ok "graph DOT generated: $(basename "$GRAPH_DOT")"
fi

for p in ReadyStarted ConfirmedStarted UnknownRefusal DriftedRecovered \
         RecordedGrant StaleGrantAfterDrift GrantStarted; do
  plog="$PROBE_LOGD/probe_${p}.log"
  set +e
  run_tlc "$plog" "cfg/probe_${p}.cfg"
  prc=$?
  set -e
  if grep -q "Invariant Probe${p} is violated" "$plog"; then
    ok "probe $p witness found (TLC rc=$prc)"
  else
    bad "probe $p produced no counterexample witness (rc=$prc, see $plog)"
  fi
done
cleanup_tlc_artifacts

if [[ -s "$GRAPH_DOT" ]]; then
  set +e
  python3 -I "$SPEC_DIR/tools/graph_check.py" "$GRAPH_DOT" \
      --probe-log "$PROBE_LOGD" --json "$BUILD/graph-report.json" \
      2>&1 | tee "$LOGD/graph-check.log"
  GC_RC=${PIPESTATUS[0]}
  set -e
  if [[ $GC_RC -ne 0 ]]; then bad "graph exit/probe proof failed"; else ok "every state has an exit and all 7 probes verify"; fi
fi

###############################################################################
say "Gate 3: revision-check ablation must violate AllSafe"
ABL_LOG="$LOGD/ablate_rev.log"
set +e
run_tlc "$ABL_LOG" cfg/ablate_rev.cfg
ABL_RC=$?
set -e
if [[ $ABL_RC -eq 0 ]]; then
  bad "ablation unexpectedly passed: StrictRev=FALSE still safe (gate has no teeth)"
elif grep -q "Invariant AllSafe is violated" "$ABL_LOG"; then
  ok "ablation violates AllSafe with StrictRev=FALSE (rc=$ABL_RC)"
else
  bad "ablation failed but did not report AllSafe violation (see $ABL_LOG)"
fi
cleanup_tlc_artifacts

###############################################################################
if [[ "${SKIP_MUTANTS:-0}" != "1" ]]; then
  say "Gate 4: orthogonal single-line mutant kill matrix"
  set +e
  python3 -I "$SPEC_DIR/tools/mutant_matrix.py" \
      --spec "$SPEC_DIR/PermConfirmU1.tla" \
      --jar "$JAR" \
      --out "$BUILD/mutant-matrix.json" \
      2>&1 | tee "$LOGD/mutant-matrix.log"
  MM_RC=${PIPESTATUS[0]}
  set -e
  if [[ $MM_RC -ne 0 ]]; then bad "mutant matrix orthogonality expectations failed"; else ok "every mutant kills exactly its directed target"; fi
else
  printf '  SKIP_MUTANTS=1 set; skipping mutant matrix\n'
fi

###############################################################################
say "Gate 5: real Go permconfirm traces refine the graph + tamper rejection"
TAMPER_FLAG=()
if [[ "$TAMPER_SELFTEST" == "1" ]]; then
  TAMPER_FLAG=(--tamper-selftest)
fi

TRACE_CORPUS="$SPEC_DIR/traces"
if [[ -d "$TRACE_CORPUS" && -s "$GRAPH_DOT" ]]; then
  set +e
  python3 -I "$SPEC_DIR/tools/trace_validate.py" "$GRAPH_DOT" \
      --trace-dir "$TRACE_CORPUS" "${TAMPER_FLAG[@]+"${TAMPER_FLAG[@]}"}" \
      --json "$BUILD/trace-report-committed.json" \
      2>&1 | tee "$LOGD/trace-validate-committed.log"
  TV_RC=${PIPESTATUS[0]}
  set -e
  if [[ $TV_RC -ne 0 ]]; then bad "committed trace corpus failed refinement/tamper check"; else ok "committed real-code corpus refines and tamper is rejected"; fi
else
  bad "committed trace corpus or graph missing"
fi

FRESH_TRACES="$BUILD/traces-fresh"
rm -rf "$FRESH_TRACES"
mkdir -p "$FRESH_TRACES"
if command -v go >/dev/null 2>&1; then
  set +e
  ( cd "$REPO_ROOT/server" && PERSONA_PERMCONFIRM_TRACE_OUT="$FRESH_TRACES" \
      go test -count=1 ./internal/assistant/task/permconfirm \
      -run '^TestPermConfirmTraceExport$' ) \
      >"$LOGD/go-trace-permconfirm.log" 2>&1
  GO_RC=$?
  set -e
  FRESH_COUNT="$(find "$FRESH_TRACES" -name '*.jsonl' | wc -l | tr -d ' ')"
  if [[ $GO_RC -ne 0 ]]; then
    bad "permconfirm trace test failed (see $LOGD/go-trace-permconfirm.log)"
  elif [[ "$FRESH_COUNT" -lt 9 ]]; then
    bad "expected >=9 regenerated trace files, found $FRESH_COUNT"
  else
    ok "regenerated $FRESH_COUNT real permconfirm trace files from current Go code"
    set +e
    python3 -I "$SPEC_DIR/tools/trace_validate.py" "$GRAPH_DOT" \
        --trace-dir "$FRESH_TRACES" "${TAMPER_FLAG[@]+"${TAMPER_FLAG[@]}"}" \
        --json "$BUILD/trace-report-fresh.json" \
        2>&1 | tee "$LOGD/trace-validate-fresh.log"
    FV_RC=${PIPESTATUS[0]}
    set -e
    if [[ $FV_RC -ne 0 ]]; then
      bad "freshly generated traces failed refinement/tamper check"
    elif ! diff -ru "$TRACE_CORPUS" "$FRESH_TRACES" >"$LOGD/trace-corpus-diff.log" 2>&1; then
      bad "committed trace corpus differs from fresh Go output (see $LOGD/trace-corpus-diff.log)"
    else
      ok "fresh Go traces match the committed corpus byte-for-byte"
    fi
  fi
else
  bad "go not found; cannot regenerate real permconfirm traces"
fi

###############################################################################
say "Summary"
TOTAL_DT=$(( $(date +%s) - START_EPOCH ))
for t in "${STAGE_TIMES[@]+"${STAGE_TIMES[@]}"}"; do printf '  %-28s %s\n' "${t%%:*}" "${t##*:}"; done
printf '  total %ss\n' "$TOTAL_DT"
if [[ ${#FAILURES[@]} -gt 0 ]]; then
  printf '\nSUITE FAILED (%d gate(s)):\n' "${#FAILURES[@]}" >&2
  for f in "${FAILURES[@]}"; do printf '  - %s\n' "$f" >&2; done
  exit 1
fi
printf '\nALL GATES GREEN\n'
