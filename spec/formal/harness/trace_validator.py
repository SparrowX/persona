#!/usr/bin/env python3
"""Refine JSONL traces against an exported TLC state graph.

Each JSONL line is one checkpoint:
  {"scenario": "<name>", "seq": 0, "actions": ["Acquire"], "state": {"gate": "locked"}}

A file may contain several recorder streams appended together. A stream starts
at `seq == 0` and ends before the next `seq == 0` or scenario change. Every
stream must number its checkpoints contiguously from 0 to N-1, run from a legal
initial state, and cross only legal edges in the exported graph. Observed
state fields must match a reached graph node; fields absent from a checkpoint
are wildcards.

Built-in `--tamper-selftest` runs every tamper class unconditionally:
illegal initial action, skipped transition, forged state, unknown action,
seq gap, interleaved scenarios, empty file, and tampered second append
segment. It also proves valid single and appended streams are accepted.

Usage:
  trace_validator.py graph.dot [trace.jsonl ...] [--trace-dir DIR] \
      [--tamper-selftest] [--json out.json]

Standard library only.
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import anti_vacuity as av  # noqa: E402

TAMPER_CLASSES = (
    "illegal initial action",
    "skipped transition",
    "forged state",
    "unknown action",
    "seq gap",
    "interleaved scenarios",
    "empty file",
    "tampered second append segment",
)


def load_trace(path: Path | str) -> list[dict]:
    """Read a JSONL trace file; raise ValueError on invalid JSON or row type."""
    trace_path = Path(path)
    records: list[dict] = []
    with trace_path.open(encoding="utf-8") as handle:
        for line_number, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except json.JSONDecodeError as exc:
                raise ValueError(f"{trace_path}:{line_number}: invalid JSON: {exc}") from exc
            if not isinstance(row, dict):
                raise ValueError(f"{trace_path}:{line_number}: JSON line is not an object")
            records.append(row)
    return records


def _clone(records: list[dict]) -> list[dict]:
    return json.loads(json.dumps(records))


def observed_fields(state: dict) -> dict:
    """Observed state fields; None values are treated as unobserved wildcards."""
    return {key: value for key, value in state.items() if value is not None}


def advance(frontier: set[str], actions: list[str], graph: av.StateGraph) -> set[str]:
    """Advance the existential frontier over the recorded action deltas."""
    for action in actions:
        base = av.base_action(str(action))
        nxt: set[str] = set()
        for node in frontier:
            for edge_action, target in graph.edges.get(node, []):
                if av.base_action(edge_action) == base:
                    nxt.add(target)
        frontier = nxt
        if not frontier:
            return set()
    return frontier


def validate_records(records: list[dict], graph: av.StateGraph) -> tuple[bool, str, dict | None]:
    """Return (ok, reason, final_observed_state)."""
    if not records:
        return False, "empty trace", None
    if not graph.starts:
        return False, "graph has no initial states", None
    frontier = set(graph.starts)
    final_state: dict | None = None
    for index, row in enumerate(records):
        if not isinstance(row, dict):
            return False, f"checkpoint {index}: row is not a JSON object", None
        actions = row.get("actions", [])
        if actions is None:
            actions = []
        if not isinstance(actions, list) or any(not isinstance(action, str) for action in actions):
            return False, f"checkpoint {index}: actions must be a list of strings", None
        state = row.get("state", {})
        if state is None:
            state = {}
        if not isinstance(state, dict):
            return False, f"checkpoint {index}: state must be an object", None
        frontier = advance(frontier, actions, graph)
        if not frontier:
            return (
                False,
                f"checkpoint {index}: action sequence {actions!r} has no legal edge from the current frontier",
                None,
            )
        observed = observed_fields(state)
        frontier = {
            node for node in frontier if av.state_matches(graph.states[node], observed)
        }
        if not frontier:
            return (
                False,
                f"checkpoint {index}: observed state {observed} matches no reached graph node",
                None,
            )
        final_state = observed
    return True, "ok", final_state


def split_segments(records: list[dict]) -> list[list[dict]]:
    """Split an append stream at scenario changes or a new seq == 0 start."""
    segments: list[list[dict]] = []
    current: list[dict] = []
    current_scenario = None
    for row in records:
        scenario = row.get("scenario") if isinstance(row, dict) else None
        seq = row.get("seq") if isinstance(row, dict) else None
        boundary = bool(current) and (
            (
                scenario is not None
                and current_scenario is not None
                and scenario != current_scenario
            )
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


def segment_structure_error(segment: list[dict]) -> str | None:
    """Reject a stream whose seq is not a contiguous 0..N-1 integer run."""
    if not segment:
        return "empty stream"
    for index, row in enumerate(segment):
        if not isinstance(row, dict):
            return f"checkpoint {index} is not a JSON object"
        seq = row.get("seq")
        if not isinstance(seq, int) or isinstance(seq, bool):
            return f"checkpoint {index}: seq {seq!r} is not an integer"
    seqs = [row["seq"] for row in segment]
    if seqs != list(range(len(seqs))):
        return f"seq {seqs} is not a contiguous 0..{len(seqs) - 1} run"
    scenarios = {row.get("scenario") for row in segment}
    if len(scenarios) > 1:
        return f"mixed scenarios {sorted(str(s) for s in scenarios)} in one stream"
    return None


def validate_file(
    records: list[dict], graph: av.StateGraph
) -> tuple[bool, str, dict | None, int]:
    """Validate a whole JSONL file, splitting append-concatenated streams.

    Returns (ok, reason, final_observed_state, stream_count).
    """
    if not isinstance(records, list):
        return False, "trace is not a list of checkpoints", None, 0
    if not records:
        return False, "empty trace", None, 0
    if any(not isinstance(row, dict) for row in records):
        return False, "trace contains a non-object JSON line", None, 0
    segments = split_segments(records)
    final_state: dict | None = None
    for index, segment in enumerate(segments):
        error = segment_structure_error(segment)
        if error:
            return False, f"stream {index}: {error}", None, len(segments)
        ok, reason, segment_final = validate_records(segment, graph)
        if not ok:
            scenario = segment[0].get("scenario", "?") if segment else "?"
            return (
                False,
                f"stream {index} ({scenario}): {reason}",
                segment_final,
                len(segments),
            )
        final_state = segment_final
    return True, "ok", final_state, len(segments)


def _select_traces(traces: dict) -> tuple[list[dict] | None, list[dict] | None, bool]:
    """Pick a primary trace and a distinct-scenario secondary for self-tests."""
    items = sorted(
        (
            (str(key), records)
            for key, records in traces.items()
            if isinstance(records, list)
            and records
            and all(isinstance(row, dict) for row in records)
        ),
        key=lambda item: (-len(item[1]), item[0]),
    )
    if not items:
        return None, None, False
    _primary_key, primary = items[0]
    primary_scenario = primary[0].get("scenario")
    for _key, records in items[1:]:
        if records[0].get("scenario") != primary_scenario:
            return primary, records, True
    secondary = _clone(primary)
    replacement = "__appended_other__"
    if primary_scenario == replacement:
        replacement = "__appended_other_2__"
    for row in secondary:
        row["scenario"] = replacement
    return primary, secondary, False


def _illegal_initial_action(graph: av.StateGraph) -> str | None:
    """Return a modeled action with no edge from any initial node, else None."""
    start_actions = graph.start_actions()
    for action in sorted(graph.actions()):
        if action not in start_actions:
            return action
    return None


def _unknown_action(graph: av.StateGraph) -> str:
    action = "__UnknownAction__"
    existing = graph.actions()
    while action in existing:
        action += "_"
    return action


def _forged_state(primary: list[dict], graph: av.StateGraph) -> dict:
    last_state = primary[-1].get("state") if isinstance(primary[-1], dict) else {}
    state = dict(last_state) if isinstance(last_state, dict) else {}
    field = None
    if graph.states:
        first_node = graph.states[sorted(graph.states)[0]]
        if first_node:
            field = sorted(first_node)[0]
    if field is None:
        state["__forged_field__"] = "__forged__"
        return state
    values = {str(node.get(field)) for node in graph.states.values() if field in node}
    forged = "__forged_value__"
    while forged in values:
        forged += "_"
    state[field] = forged
    return state


def _expect_rejected(records: list[dict], graph: av.StateGraph) -> tuple[bool, str]:
    ok, reason, _final, _streams = validate_file(records, graph)
    if ok:
        return False, "tamper was ACCEPTED"
    return True, reason


def _tamper_illegal_initial_action(primary, secondary, graph) -> tuple[bool, str]:
    if not primary:
        return False, "no non-empty trace loaded"
    action = _illegal_initial_action(graph)
    if action is None:
        if not graph.actions():
            return False, (
                "graph models no actions; cannot construct an illegal-initial-action "
                "fixture (fail closed)"
            )
        return False, (
            "every modeled action has an edge from an initial state; cannot construct "
            "an illegal-initial-action fixture (fail closed)"
        )
    mutated = _clone(primary)
    mutated[0]["actions"] = [action]
    passed, detail = _expect_rejected(mutated, graph)
    return passed, f"action={action}; {detail}"


def _skipped_transition_candidate(
    records: list[dict], graph: av.StateGraph
) -> tuple[int | None, str]:
    """Find a checkpoint whose actions carry a real observed state change.

    A candidate needs a non-empty action list, a different observed state from
    the previous checkpoint, and no node in the frontier before its actions
    that already matches its observed state. That last condition ensures
    clearing the actions skips an observed transition instead of accepting a
    pseudo-change caused only by an omitted or null field.
    """
    offset = 0
    for segment in split_segments(records):
        frontier = set(graph.starts)
        previous_observed: dict | None = None
        for local_index, row in enumerate(segment):
            index = offset + local_index
            if not isinstance(row, dict):
                return None, f"checkpoint {index} is not a JSON object (fail closed)"
            actions = row.get("actions", [])
            if actions is None:
                actions = []
            state = row.get("state", {})
            if state is None:
                state = {}
            if not isinstance(actions, list) or any(
                not isinstance(action, str) for action in actions
            ):
                return None, f"checkpoint {index}: actions must be a list of strings (fail closed)"
            if not isinstance(state, dict):
                return None, f"checkpoint {index}: state must be an object (fail closed)"
            observed = observed_fields(state)
            if (
                local_index > 0
                and actions
                and previous_observed is not None
                and not av._values_equal(previous_observed, observed)
                and frontier
                and not any(
                    av.state_matches(graph.states[node], observed) for node in frontier
                )
            ):
                return index, f"observed state changes at checkpoint {index}"
            if not frontier:
                return None, f"prefix before checkpoint {index} matches no graph node (fail closed)"
            next_frontier = advance(frontier, actions, graph)
            if not next_frontier:
                return None, (
                    f"checkpoint {index}: action sequence {actions!r} has no legal edge "
                    "from the current frontier (fail closed)"
                )
            next_frontier = {
                node for node in next_frontier if av.state_matches(graph.states[node], observed)
            }
            if not next_frontier:
                return None, (
                    f"checkpoint {index}: observed state {observed} matches no reached "
                    "graph node (fail closed)"
                )
            frontier = next_frontier
            previous_observed = observed
        offset += len(segment)
    return None, (
        "no trace with an observed-state-changing transition that cannot stay put "
        "to skip (fail closed)"
    )


def _tamper_skipped_transition(primary, secondary, graph) -> tuple[bool, str]:
    reasons: list[str] = []
    for candidate in (primary, secondary):
        if not candidate:
            continue
        index, detail = _skipped_transition_candidate(candidate, graph)
        if index is None:
            reasons.append(detail)
            continue
        mutated = _clone(candidate)
        mutated[index]["actions"] = []
        passed, rejection = _expect_rejected(mutated, graph)
        return passed, f"cleared actions at checkpoint {index} ({detail}); {rejection}"
    if not reasons:
        return False, "no non-empty trace loaded (fail closed)"
    return False, reasons[-1]


def _tamper_forged_state(primary, secondary, graph) -> tuple[bool, str]:
    if not primary:
        return False, "no non-empty trace loaded"
    mutated = _clone(primary)
    forged = _forged_state(primary, graph)
    mutated[-1]["state"] = forged
    passed, detail = _expect_rejected(mutated, graph)
    return passed, f"forged {forged}; {detail}"


def _tamper_unknown_action(primary, secondary, graph) -> tuple[bool, str]:
    if not primary:
        return False, "no non-empty trace loaded"
    action = _unknown_action(graph)
    mutated = _clone(primary)
    mutated[0]["actions"] = [action]
    passed, detail = _expect_rejected(mutated, graph)
    return passed, f"action={action}; {detail}"


def _tamper_seq_gap(primary, secondary, graph) -> tuple[bool, str]:
    if not primary:
        return False, "no non-empty trace loaded"
    mutated = _clone(primary)
    mutated[-1]["seq"] = len(mutated) + 5
    passed, detail = _expect_rejected(mutated, graph)
    return passed, detail


def _tamper_interleaved_scenarios(primary, secondary, graph) -> tuple[bool, str]:
    if not primary or not secondary:
        return False, "no non-empty trace loaded"
    # Build contiguous seq 0,1,2 across two scenarios in one segment so the
    # validator reaches the mixed-scenario rejection instead of failing first
    # on a non-contiguous seq run.
    rows: list[dict] = []
    for index in range(3):
        if index < len(primary):
            source = primary[index]
        else:
            source = secondary[(index - len(primary)) % len(secondary)]
        rows.append(_clone([source])[0])
    primary_scenario = primary[0].get("scenario")
    secondary_scenario = secondary[0].get("scenario")
    if primary_scenario is not None:
        scenarios = [primary_scenario, None, primary_scenario]
    else:
        alternate = (
            secondary_scenario if secondary_scenario is not None else "__other_scenario__"
        )
        scenarios = [None, alternate, None]
    for index, row in enumerate(rows):
        row["seq"] = index
        row["scenario"] = scenarios[index]
    passed, detail = _expect_rejected(rows, graph)
    return passed, f"scenarios={scenarios}; {detail}"


def _tamper_empty_file(primary, secondary, graph) -> tuple[bool, str]:
    ok, reason, _final, streams = validate_file([], graph)
    return (not ok), f"streams={streams}; {reason}"


def _tamper_second_append_segment(primary, secondary, graph) -> tuple[bool, str]:
    if not primary or not secondary:
        return False, "no non-empty trace loaded"
    bad_second = _clone(secondary)
    action = _unknown_action(graph)
    bad_second[0]["actions"] = [action]
    combined = _clone(primary) + bad_second
    passed, detail = _expect_rejected(combined, graph)
    return passed, f"tampered second segment with action={action}; {detail}"


_TAMPER_EVALUATORS = (
    ("illegal initial action", _tamper_illegal_initial_action),
    ("skipped transition", _tamper_skipped_transition),
    ("forged state", _tamper_forged_state),
    ("unknown action", _tamper_unknown_action),
    ("seq gap", _tamper_seq_gap),
    ("interleaved scenarios", _tamper_interleaved_scenarios),
    ("empty file", _tamper_empty_file),
    ("tampered second append segment", _tamper_second_append_segment),
)


def tamper_selftest(traces: dict, graph: av.StateGraph) -> list[dict]:
    """Run every tamper class unconditionally; each must be rejected.

    No class is gated on trace length, scenario count, or another check, so a
    missing fixture produces a FAIL result rather than a skipped class.
    """
    primary, secondary, _actual_second = _select_traces(traces)
    results: list[dict] = []
    for class_name, evaluator in _TAMPER_EVALUATORS:
        passed, detail = evaluator(primary, secondary, graph)
        results.append(
            {
                "class": class_name,
                "ok": bool(passed),
                "passed": bool(passed),
                "detail": detail,
            }
        )
    return results


def append_acceptance_checks(traces: dict, graph: av.StateGraph) -> list[dict]:
    """Prove valid single traces and appended streams are accepted."""
    primary, secondary, actual_second = _select_traces(traces)
    results: list[dict] = []

    def add(name: str, passed: bool, detail: str) -> None:
        results.append(
            {"class": name, "ok": bool(passed), "passed": bool(passed), "detail": detail}
        )

    if primary is None or secondary is None:
        for name in (
            "genuine trace accepted",
            "second trace accepted",
            "same-scenario repeated append accepted",
            "multi-scenario append accepted",
        ):
            add(name, False, "no non-empty trace loaded")
        return results
    ok, reason, _final, streams = validate_file(primary, graph)
    add("genuine trace accepted", ok and streams == 1, f"streams={streams} {reason}")
    ok, reason, _final, streams = validate_file(secondary, graph)
    suffix = "" if actual_second else " (derived from first trace)"
    add("second trace accepted", ok and streams == 1, f"streams={streams} {reason}{suffix}")
    repeated = _clone(primary) + _clone(primary)
    ok, reason, _final, streams = validate_file(repeated, graph)
    add(
        "same-scenario repeated append accepted",
        ok and streams == 2,
        f"streams={streams} {reason}",
    )
    multi = _clone(primary) + _clone(secondary)
    ok, reason, _final, streams = validate_file(multi, graph)
    add("multi-scenario append accepted", ok and streams == 2, f"streams={streams} {reason}")
    return results


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0] if __doc__ else "")
    parser.add_argument("dot", type=Path)
    parser.add_argument("traces", nargs="*", type=Path)
    parser.add_argument("--trace-dir", type=Path, default=None)
    parser.add_argument("--tamper-selftest", action="store_true")
    parser.add_argument("--json", type=Path, default=None)
    args = parser.parse_args(argv)

    try:
        graph = av.parse_graph(args.dot)
    except av.GraphError as exc:
        print(f"FAIL: cannot parse graph: {exc}", file=sys.stderr)
        return 2
    print(
        f"graph: {len(graph.states)} states, {graph.edge_count} edges, "
        f"{len(graph.starts)} initial"
    )

    files: list[Path] = list(args.traces)
    if args.trace_dir is not None:
        files.extend(sorted(args.trace_dir.glob("*.jsonl")))
    if not files:
        print("FAIL: no trace files given", file=sys.stderr)
        return 2

    traces: dict[str, list[dict]] = {}
    report: dict = {"traces": {}, "selftest": {}}
    all_ok = True
    total_checkpoints = 0
    for path in files:
        load_error = None
        try:
            records = load_trace(path)
        except ValueError as exc:
            records = []
            load_error = str(exc)
        traces[str(path)] = records
        if load_error is not None:
            ok, reason, _final, streams = False, f"load error: {load_error}", None, 0
        else:
            ok, reason, _final, streams = validate_file(records, graph)
        total_checkpoints += len(records)
        scenarios = sorted(
            {str(row.get("scenario", "?")) for row in records if isinstance(row, dict)}
        )
        print(
            f"TRACE {path.name:42s} checkpoints={len(records):3d} streams={streams} "
            f"scenarios={','.join(scenarios)} {'INSIDE' if ok else 'OUTSIDE'}"
        )
        if not ok:
            print(f"    REJECTED: {reason}")
            all_ok = False
        report["traces"][str(path)] = {
            "checkpoints": len(records),
            "streams": streams,
            "ok": ok,
            "reason": reason,
            "scenarios": scenarios,
        }

    if args.tamper_selftest:
        print("\ntamper / append-split self-test:")
        acceptance = append_acceptance_checks(traces, graph)
        for check in acceptance:
            mark = "PASS" if check["passed"] else "FAIL"
            print(f"  [{mark}] {check['class']} ({check['detail']})")
            if not check["passed"]:
                all_ok = False
        tamper = tamper_selftest(traces, graph)
        for check in tamper:
            mark = "PASS" if check["passed"] else "FAIL"
            print(f"  [{mark}] {check['class']} rejected ({check['detail']})")
            if not check["passed"]:
                all_ok = False
        report["selftest"] = {"acceptance": acceptance, "tamper": tamper}

    if args.json is not None:
        args.json.parent.mkdir(parents=True, exist_ok=True)
        args.json.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    if all_ok:
        extra = " and every tamper check was rejected" if args.tamper_selftest else ""
        print(
            f"\nPASS: {len(files)} trace file(s), {total_checkpoints} checkpoints "
            f"are inside the legal transition graph{extra}"
        )
        return 0
    print("\nFAIL: one or more traces are outside the graph or a tamper check failed")
    return 1


if __name__ == "__main__":
    sys.exit(main())
