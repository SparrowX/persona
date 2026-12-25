#!/usr/bin/env python3
"""Refine real Go JSONL traces against the TLC PermConfirmU1 graph.

Each JSONL file is one scenario: ordered checkpoints with an action delta and
a normalized state projection. The validator keeps the set of graph nodes
consistent with every checkpoint so far (an existential frontier), advances it
through the recorded action labels, and filters by the observed fields. A
trace is inside the legal transition graph iff the frontier never becomes
empty. Fields absent from a checkpoint are unobserved wildcards.

The built-in tamper self-test mutates genuine traces and requires every
illegal mutation to be rejected, and proves append-stream splitting stays
strict.

Usage:
  trace_validate.py graph.dot [trace.jsonl ...] [--json out.json]
  trace_validate.py graph.dot --trace-dir DIR [--tamper-selftest]
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import graph_check as gc  # noqa: E402


def observed_fields(state: dict):
    """Yield (graph_field, value) for fields the trace actually observed."""
    for key, value in state.items():
        if value is None:
            continue
        yield key, value


def advance(frontier, actions, edges):
    for action in actions or []:
        base = gc.base_action(str(action))
        nxt = set()
        for a in frontier:
            for act, b in edges.get(a, []):
                if gc.base_action(act) == base:
                    nxt.add(b)
        frontier = nxt
        if not frontier:
            return frontier
    return frontier


def matches(node_fields: dict, state: dict) -> bool:
    for key, value in observed_fields(state):
        if key not in node_fields or node_fields[key] != value:
            return False
    return True


def split_segments(records):
    """Split one concatenated append stream into independent recorder streams.

    A boundary is a change of ``scenario`` or a new ``seq == 0`` recorder start.
    """
    segments = []
    current = []
    current_scenario = None
    for row in records:
        scenario = row.get("scenario")
        seq = row.get("seq")
        boundary = bool(current) and (
            (scenario is not None
             and current_scenario is not None
             and scenario != current_scenario)
            or seq == 0
        )
        if boundary:
            segments.append(current)
            current = []
        current.append(row)
        current_scenario = scenario
    if current:
        segments.append(current)
    return segments


def segment_structure_error(segment):
    """Reject an interleaved/tampered stream that is not one contiguous seq run."""
    seqs = [row.get("seq") for row in segment]
    if seqs and all(isinstance(s, int) and not isinstance(s, bool) for s in seqs):
        if seqs != list(range(len(seqs))):
            return f"seq {seqs} is not a contiguous 0..{len(seqs) - 1} run"
    scenarios = {row.get("scenario") for row in segment}
    if len(scenarios) > 1:
        return f"mixed scenarios {sorted(str(s) for s in scenarios)} in one stream"
    return None


def validate_records(records, states, edges, starts):
    """Return (ok, reason, final_started)."""
    if not records:
        return False, "empty trace", None
    frontier = set(starts)
    for i, row in enumerate(records):
        actions = row.get("actions", []) or []
        state = row.get("state", {})
        frontier = advance(frontier, actions, edges)
        if not frontier:
            return False, f"checkpoint {i}: action sequence {actions!r} has no legal edge", None
        frontier = {n for n in frontier if matches(states[n], state)}
        if not frontier:
            observed = dict(observed_fields(state))
            return False, f"checkpoint {i}: observed state {observed} matches no reached graph node", None
    final = records[-1].get("state", {})
    return True, "ok", final.get("started")


def validate_file(records, states, edges, starts):
    """Validate a whole JSONL file, splitting append-concatenated streams."""
    if not records:
        return False, "empty trace", None, 0
    segments = split_segments(records)
    final = None
    for index, segment in enumerate(segments):
        struct_err = segment_structure_error(segment)
        if struct_err:
            return False, f"stream {index}: {struct_err}", None, len(segments)
        ok, reason, started = validate_records(segment, states, edges, starts)
        if not ok:
            scenario = segment[0].get("scenario", "?") if segment else "?"
            return False, f"stream {index} ({scenario}): {reason}", started, len(segments)
        final = started
    return True, "ok", final, len(segments)


def load_trace(path: Path):
    records = []
    with path.open(encoding="utf-8") as fh:
        for ln, line in enumerate(fh, 1):
            line = line.strip()
            if not line:
                continue
            try:
                records.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise ValueError(f"{path}:{ln}: invalid JSON: {exc}") from exc
    return records


def tamper_selftest(traces, states, edges, starts):
    """Mutate real traces and confirm each illegal mutation is rejected."""
    checks = []

    def check(label, passed, detail=""):
        checks.append((label, bool(passed), detail))

    def clone(x):
        return json.loads(json.dumps(x))

    full = {p: recs for p, recs in traces.items() if recs}
    if not full:
        check("non-empty trace loaded", False, "no traces")
        return checks

    base_path, records = max(full.items(), key=lambda kv: len(kv[1]))
    ok, reason, _, _ = validate_file(records, states, edges, starts)
    check(f"genuine trace accepted ({Path(base_path).name})", ok, reason)

    # 1. Illegal first action: StartPass is disabled at Init (keptRev = 0).
    m = clone(records)
    m[0]["actions"] = ["StartPass"]
    ok, reason, _, _ = validate_file(m, states, edges, starts)
    check("illegal first action StartPass rejected", not ok, reason)

    # 2. Skipped Preview/Submit jump: Apply after Preview with submittedRev = 0.
    candidates = [(p, r) for p, r in full.items()
                  if len(r) >= 2 and r[0].get("state", {}).get("submittedRev") == 0
                  and (r[1].get("actions") or []) != []]
    if candidates:
        p, recs = max(candidates, key=lambda kv: len(kv[1]))
        m = clone(recs)
        m[1]["actions"] = ["Apply"]
        ok, reason, _, _ = validate_file(m, states, edges, starts)
        check("skipped Preview/Submit jump to Apply rejected", not ok, reason)
    else:
        check("skipped Preview/Submit jump to Apply rejected", False, "no candidate trace")

    # 3. Forged state: records = 1 with grantRev = 0 never exists in the graph.
    m = clone(records)
    m[-1]["state"]["records"] = 1
    m[-1]["state"]["grantRev"] = 0
    m[-1]["state"]["recordedAtRev"] = 0
    ok, reason, _, _ = validate_file(m, states, edges, starts)
    check("forged recorded-without-revision state rejected", not ok, reason)

    # 4. Forged started state without an applied revision.
    m = clone(records)
    m[-1]["state"]["started"] = True
    m[-1]["state"]["keptRev"] = 0
    ok, reason, _, _ = validate_file(m, states, edges, starts)
    check("forged started-without-kept-revision state rejected", not ok, reason)

    # 5. Action impossible in the reached state: ReplaySame before any decision.
    targets = [(p, r) for p, r in full.items()
               if any(rw.get("state", {}).get("records") == 0 for rw in r)]
    if targets:
        p, recs = max(targets, key=lambda kv: len(kv[1]))
        idx = next(i for i, rw in enumerate(recs)
                   if rw.get("state", {}).get("records") == 0)
        m = clone(recs)[:idx + 1]
        m[idx]["actions"] = ["ReplaySame"]
        ok, reason, _, _ = validate_file(m, states, edges, starts)
        check("ReplaySame before a recorded decision rejected", not ok, reason)
    else:
        check("ReplaySame before a recorded decision rejected", False, "no candidate trace")

    # 6. Every loaded trace must reject a nonexistent action name.
    for path, recs in full.items():
        m = clone(recs)
        if not m:
            continue
        m[0]["actions"] = ["DefinitelyNotAnAction"]
        ok, _, _, _ = validate_file(m, states, edges, starts)
        check(f"unknown action rejected for {Path(path).name}", not ok, "no edge")

    return checks


def append_split_selftest(traces, states, edges, starts):
    """Prove single-file append streams split by scenario/seq=0 and stay strict."""
    checks = []

    def check(label, passed, detail=""):
        checks.append((label, bool(passed), detail))

    full = [recs for recs in traces.values() if recs]
    if not full:
        check("append-split self-test needs a trace", False, "no trace")
        return checks

    primary = max(full, key=len)
    primary_scenario = primary[0].get("scenario")
    other = next((r for r in full if r[0].get("scenario") != primary_scenario), None)

    repeated = json.loads(json.dumps(primary)) + json.loads(json.dumps(primary))
    parts = split_segments(repeated)
    ok, reason, _run, nseg = validate_file(repeated, states, edges, starts)
    check("same-scenario repeated append splits into 2 streams",
          len(parts) == 2 and nseg == 2, f"segments={len(parts)}")
    check("same-scenario repeated append accepted", ok, reason)

    if other is not None:
        multi = json.loads(json.dumps(primary)) + json.loads(json.dumps(other))
        parts = split_segments(multi)
        ok, reason, _run, nseg = validate_file(multi, states, edges, starts)
        check("multi-scenario append splits into 2 streams",
              len(parts) == 2 and nseg == 2, f"segments={len(parts)}")
        check("multi-scenario append accepted", ok, reason)

        tampered = json.loads(json.dumps(other))
        tampered[0]["actions"] = ["DefinitelyNotAnAction"]
        bad = json.loads(json.dumps(primary)) + tampered
        ok, reason, _run, _n = validate_file(bad, states, edges, starts)
        check("tamper in appended second stream rejected", not ok, reason)

    # Always run the seq-gap case, independently of having another scenario.
    gap = json.loads(json.dumps(primary))
    if len(gap) >= 3:
        gap[1]["seq"] = 5
        ok, reason, _run, _n = validate_file(gap, states, edges, starts)
        check("seq gap within a stream rejected", not ok, reason)
    else:
        check("seq gap within a stream rejected", False,
              "primary trace has fewer than 3 checkpoints")

    ok, reason, _run, nseg = validate_file([], states, edges, starts)
    check("empty single file rejected", not ok and nseg == 0, reason)

    if other is not None and len(primary) >= 2 and len(other) >= 1:
        interleave = [
            json.loads(json.dumps(primary[0])),
            json.loads(json.dumps(other[0])),
            json.loads(json.dumps(primary[1])),
        ]
        ok, reason, _run, _n = validate_file(interleave, states, edges, starts)
        check("interleaved scenarios rejected", not ok, reason)

    return checks


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("dot", type=Path)
    ap.add_argument("traces", nargs="*", type=Path)
    ap.add_argument("--trace-dir", type=Path, default=None)
    ap.add_argument("--json", type=Path, default=None)
    ap.add_argument("--tamper-selftest", action="store_true")
    args = ap.parse_args()

    states, edges, starts = gc.parse_graph(args.dot)
    print(f"graph: {len(states)} states, {sum(len(v) for v in edges.values())} edges, "
          f"{len(starts)} initial")

    files = list(args.traces)
    if args.trace_dir:
        files += sorted(args.trace_dir.glob("*.jsonl"))
    if not files:
        print("ERROR: no trace files given")
        return 2

    traces = {}
    report = {"traces": {}}
    all_ok = True
    total_cp = 0
    for path in files:
        records = load_trace(path)
        traces[str(path)] = records
        ok, reason, final_started, nseg = validate_file(records, states, edges, starts)
        total_cp += len(records)
        scenarios = sorted({r.get("scenario", "?") for r in records})
        seg_note = f"streams={nseg} " if nseg != 1 else ""
        print(f"TRACE {path.name:42s} checkpoints={len(records):3d} "
              f"{seg_note}scenario={','.join(scenarios)} final_started={final_started} "
              f"{'INSIDE' if ok else 'OUTSIDE'}")
        if not ok:
            print(f"    REJECTED: {reason}")
            all_ok = False
        report["traces"][path.name] = {"checkpoints": len(records), "streams": nseg,
                                        "ok": ok, "reason": reason,
                                        "final_started": final_started}

    if args.tamper_selftest:
        print("\ntamper / append-split self-test:")
        for label, passed, detail in tamper_selftest(traces, states, edges, starts):
            print(f"  [{'PASS' if passed else 'FAIL'}] {label} ({detail})")
            if not passed:
                all_ok = False
        for label, passed, detail in append_split_selftest(traces, states, edges, starts):
            print(f"  [{'PASS' if passed else 'FAIL'}] {label} ({detail})")
            if not passed:
                all_ok = False

    if args.json:
        args.json.write_text(json.dumps(report, indent=2), encoding="utf-8")

    if all_ok:
        print(f"\nPASS: {len(files)} real permconfirm trace(s), {total_cp} checkpoints "
              f"are inside the legal transition graph")
        return 0
    print("\nFAIL: one or more traces are outside the graph or a tamper was accepted")
    return 1


if __name__ == "__main__":
    sys.exit(main())
