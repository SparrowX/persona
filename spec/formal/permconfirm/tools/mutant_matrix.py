#!/usr/bin/env python3
"""Directed single-line mutant kill matrix for PermConfirmU1.

Each mutant is an isolated, one-spot perturbation of the canonical spec
(generated under build/mutants/<id>/); the checked-in PermConfirmU1.tla is
never modified. For every mutant we run TLC against each named safety
invariant. A valid anti-vacuity matrix shows each directed mutant killed by
exactly its intended invariant and by no unrelated invariant.

Usage:
  mutant_matrix.py --spec PermConfirmU1.tla --jar /path/tla2tools.jar \
      --out build/mutant-matrix.json [--report-only]

Exit code 0 when the matrix matches the declared expectations (or
--report-only is given); 1 otherwise.
"""
from __future__ import annotations

import argparse
import json
import subprocess
import sys
import time
from pathlib import Path

INVARIANTS = [
    "I1_AppliedMatchesApproved",
    "I2_StartedMatchesCurrentPreview",
    "I3_ConfirmedUnverifiedApplied",
    "I4_NoUnsupportedApplied",
    "I5_SingleDecisionRecorded",
    "I6_GrantRecordedAtRevision",
    "I7_GrantStartMatchesRecorded",
]

# Each mutation changes exactly one guard/definition. ``old`` must occur
# exactly once in the canonical source. ``target`` is the invariant expected
# to kill it; ``expect_kills`` lists the exact set that must fail.
MUTANTS = [
    {
        "id": "M1_apply_stale_revision",
        "title": "Apply drops the submitted-revision-equals-fresh check",
        "target": "I1_AppliedMatchesApproved",
        "old": "ApplyRevisionOK == IF StrictRev THEN submittedRev = rev ELSE TRUE",
        "new": "ApplyRevisionOK == TRUE",
        "expect_kills": ["I1_AppliedMatchesApproved"],
    },
    {
        "id": "M2_start_stale_revision",
        "title": "StartPass drops the applied-revision-equals-current check",
        "target": "I2_StartedMatchesCurrentPreview",
        "old": "StartRevisionOK == IF StrictRev THEN keptRev = rev ELSE TRUE",
        "new": "StartRevisionOK == TRUE",
        "expect_kills": ["I2_StartedMatchesCurrentPreview"],
    },
    {
        "id": "M3_apply_unconfirmed_unverified",
        "title": "Apply accepts an unverified row without the owner's confirmation",
        "target": "I3_ConfirmedUnverifiedApplied",
        "old": '     \\/ reason = "unverified" /\\ submittedConfirm',
        "new": '     \\/ reason = "unverified"',
        "expect_kills": ["I3_ConfirmedUnverifiedApplied"],
    },
    {
        "id": "M4_apply_unsupported_row",
        "title": "Apply accepts a row blocked as unsupported",
        "target": "I4_NoUnsupportedApplied",
        "old": '  /\\ \\/ reason = ""\n     \\/ reason = "unverified" /\\ submittedConfirm',
        "new": '  /\\ \\/ reason # "unverified"\n     \\/ reason = "unverified" /\\ submittedConfirm',
        "expect_kills": ["I4_NoUnsupportedApplied"],
    },
    {
        "id": "M5_record_stale_answer",
        "title": "RecordGrant drops the answered-revision-equals-offer check",
        "target": "I6_GrantRecordedAtRevision",
        "old": "  /\\ s = offerRev /\\ offerRev = rev",
        "new": "  /\\ TRUE",
        "expect_kills": ["I6_GrantRecordedAtRevision"],
    },
    {
        "id": "M6_record_by_default",
        "title": "RecordGrant allows a grant taken by default (no owner press)",
        "target": "I6_GrantRecordedAtRevision",
        "old": "  /\\ d = FALSE",
        "new": "  /\\ TRUE",
        "expect_kills": ["I6_GrantRecordedAtRevision"],
    },
    {
        "id": "M7_record_twice",
        "title": "RecordGrant records the decision a second time",
        "target": "I5_SingleDecisionRecorded",
        "old": "  /\\ records = 0\n  /\\ d = FALSE",
        "new": "  /\\ records < 2\n  /\\ d = FALSE",
        "expect_kills": ["I5_SingleDecisionRecorded"],
    },
    {
        "id": "M8_grant_start_stale_revision",
        "title": "GrantStartPass drops the recorded-revision-equals-current check",
        "target": "I7_GrantStartMatchesRecorded",
        "old": "GrantStartRevisionOK == IF StrictRev THEN grantRev = rev ELSE TRUE",
        "new": "GrantStartRevisionOK == TRUE",
        "expect_kills": ["I7_GrantStartMatchesRecorded"],
    },
]

CFG_TEMPLATE = """CONSTANTS StrictRev = TRUE
INIT Init
NEXT Next
INVARIANT {inv}
CHECK_DEADLOCK FALSE
"""


def run_tlc(cwd: Path, jar: Path, cfg_name: str, tla_name: str, timeout: int = 120):
    started = time.monotonic()
    proc = subprocess.run(
        ["java", "-jar", str(jar), "-config", cfg_name, tla_name],
        cwd=cwd, capture_output=True, text=True, timeout=timeout,
    )
    elapsed = time.monotonic() - started
    out = proc.stdout + proc.stderr
    return proc.returncode, out, elapsed


def classify_invariant(rc: int, out: str, inv: str) -> str:
    if f"Invariant {inv} is violated" in out or "Invariant AllSafe is violated" in out:
        return "killed"
    if "No error has been found" in out:
        return "survived"
    if "is violated" in out:
        return "killed"
    if rc != 0:
        return "error"
    return "survived"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--spec", required=True, type=Path)
    ap.add_argument("--jar", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--report-only", action="store_true")
    args = ap.parse_args()

    spec_src = args.spec.read_text(encoding="utf-8")
    mroot = args.out.parent / "mutants"
    matrix = {"spec": str(args.spec), "mutants": []}

    for m in MUTANTS:
        occurrences = spec_src.count(m["old"])
        if occurrences != 1:
            print(f"ERROR {m['id']}: anchor occurs {occurrences} times (need exactly 1)")
            return 2
        mutated = spec_src.replace(m["old"], m["new"], 1)
        mdir = mroot / m["id"]
        logdir = mdir / "logs"
        logdir.mkdir(parents=True, exist_ok=True)
        (mdir / "PermConfirmU1.tla").write_text(mutated, encoding="utf-8")

        row = {"id": m["id"], "title": m["title"], "target": m["target"],
               "expect_kills": m["expect_kills"], "invariants": {}, "runs": []}

        for inv in INVARIANTS:
            cfg_name = f"cfg_{inv}.cfg"
            (mdir / cfg_name).write_text(CFG_TEMPLATE.format(inv=inv), encoding="utf-8")
            try:
                rc, out, elapsed = run_tlc(mdir, args.jar, cfg_name, "PermConfirmU1.tla")
            except subprocess.TimeoutExpired:
                row["invariants"][inv] = "timeout"
                continue
            (logdir / f"{inv}.log").write_text(out, encoding="utf-8")
            verdict = classify_invariant(rc, out, inv)
            row["invariants"][inv] = verdict
            row["runs"].append({"invariant": inv, "rc": rc,
                                "seconds": round(elapsed, 2), "verdict": verdict})
            print(f"{m['id']:32s} {inv:34s} {verdict:9s} rc={rc:3d} {elapsed:5.1f}s")

        kills = sorted(i for i, v in row["invariants"].items() if v == "killed")
        row["actual_kills"] = kills
        matrix["mutants"].append(row)

    args.out.write_text(json.dumps(matrix, indent=2), encoding="utf-8")
    print(f"\nwrote {args.out}")

    if args.report_only:
        return 0

    failures = []
    for row in matrix["mutants"]:
        expected = set(row["expect_kills"])
        actual = set(row["actual_kills"])
        if expected != actual:
            failures.append(f"{row['id']}: expected kills {sorted(expected)}, "
                            f"got {sorted(actual)}")
        if row["target"] not in actual:
            failures.append(f"{row['id']}: target {row['target']} not killed")
    if failures:
        print("\nMATRIX EXPECTATION FAILURES:")
        for f in failures:
            print("  -", f)
        return 1
    print("\nPASS: every mutant kills exactly its directed target")
    return 0


if __name__ == "__main__":
    sys.exit(main())
