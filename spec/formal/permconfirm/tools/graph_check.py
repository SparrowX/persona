#!/usr/bin/env python3
"""Independent verification of the TLC state graph for PermConfirmU1.

This parses the DOT graph TLC exports with `-dump dot,actionlabels` and does
not trust TLC's own verdicts:

  1. Every reachable state has at least one enabled action (no unintended
     terminal / deadlock).
  2. Every modeled action family (accept, refuse, drift, offer, decision,
     replay, grant start, finish) actually carries edges in the graph.
  3. Every named reachability probe target is reachable; BFS computes the
     shortest action sequence. When TLC witness logs are supplied, the witness
     is replayed over the parsed graph and must land on the target and be
     BFS-minimal.

Usage:
  graph_check.py graph.dot [--probe-log DIR] [--json out.json]
"""
from __future__ import annotations

import argparse
import json
import re
import sys
from collections import defaultdict, deque
from pathlib import Path

NODE_START_RE = re.compile(r"^(-?\d+)\s+\[label=\"")
EDGE_START_RE = re.compile(r"^(-?\d+) -> (-?\d+) \[label=\"")
FIELD_RE = re.compile(r"^/\\\s+([A-Za-z_]+)\s*=\s*(.*)$")

# Action families that must carry edges in the strict graph. A deletion of any
# of these must fail the gate (anti-vacuous action coverage).
REQUIRED_ACTIONS = {
    "Preview", "Drift",
    "SubmitAccepted", "SubmitRefused", "Apply", "StartPass", "StartRefused",
    "Offer", "AnswerStale", "AnswerDefault", "AnswerInvalid", "RecordGrant",
    "ReplaySame", "ReplayMismatch", "GrantStartPass", "GrantStartRefused",
    "Finish",
}

# Probe targets: name -> predicate over a parsed state, mirroring the negated
# Probe* operators in PermConfirmU1.tla.
PROBES = {
    "ReadyStarted": lambda s: s.get("started") is True and s.get("reason") == ""
    and s.get("keptRev") == 1,
    "ConfirmedStarted": lambda s: s.get("started") is True
    and s.get("reason") == "unverified" and s.get("keptConfirm") is True,
    "UnknownRefusal": lambda s: s.get("submittedRev") == 3,
    "DriftedRecovered": lambda s: s.get("started") is True and s.get("keptRev") == 2,
    "RecordedGrant": lambda s: s.get("records") == 1 and s.get("grantRev") == 1
    and s.get("grantMode") == "default",
    "StaleGrantAfterDrift": lambda s: s.get("records") == 1 and s.get("rev") == 2
    and s.get("grantRev") == 1,
    "GrantStarted": lambda s: s.get("grantStarted") is True and s.get("grantRev") == 1,
}


def read_quoted(line: str, start: int):
    """Read a DOT quoted string beginning at line[start]=='\"'."""
    i = start + 1
    out = []
    while i < len(line):
        ch = line[i]
        if ch == "\\" and i + 1 < len(line):
            nxt = line[i + 1]
            out.append({"n": "\n", '"': '"', "\\": "\\"}.get(nxt, nxt))
            i += 2
            continue
        if ch == '"':
            return "".join(out), i + 1
        out.append(ch)
        i += 1
    return "".join(out), i


def parse_edge(line: str):
    m = EDGE_START_RE.match(line)
    if not m:
        return None
    action, _ = read_quoted(line, m.end() - 1)
    return m.group(1), m.group(2), action


def unescape_dot_label(raw: str) -> str:
    out = []
    i = 0
    while i < len(raw):
        ch = raw[i]
        if ch == "\\" and i + 1 < len(raw):
            nxt = raw[i + 1]
            if nxt == "n":
                out.append("\n")
            elif nxt == '"':
                out.append('"')
            elif nxt == "\\":
                out.append("\\")
            else:
                out.append(nxt)
            i += 2
            continue
        out.append(ch)
        i += 1
    return "".join(out)


def split_node_line(line: str):
    """Return (node_id, raw_label, attrs) from a DOT node statement."""
    m = NODE_START_RE.match(line)
    if not m:
        return None
    nid = m.group(1)
    start = m.end()
    i = start
    while i < len(line):
        if line[i] == "\\" and i + 1 < len(line):
            i += 2
            continue
        if line[i] == '"':
            break
        i += 1
    raw_label = line[start:i]
    rest = line[i + 1:]
    close = rest.find("]")
    attrs = rest[:close] if close >= 0 else rest
    return nid, raw_label, attrs


def parse_value(text: str):
    text = text.strip()
    if text == "TRUE":
        return True
    if text == "FALSE":
        return False
    if text.startswith('"') and text.endswith('"'):
        return text[1:-1]
    try:
        return int(text)
    except ValueError:
        return text


def parse_graph(path: Path):
    states: dict[str, dict] = {}
    starts: set[str] = set()
    edges: dict[str, list[tuple[str, str]]] = defaultdict(list)
    with path.open(encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            edge = parse_edge(line)
            if edge:
                a, b, action = edge
                edges[a].append((action, b))
                continue
            parsed_node = split_node_line(line)
            if parsed_node:
                nid, raw_label, attrs = parsed_node
                fields: dict[str, object] = {}
                for raw_line in unescape_dot_label(raw_label).splitlines():
                    fm = FIELD_RE.match(raw_line.strip())
                    if fm:
                        fields[fm.group(1)] = parse_value(fm.group(2))
                states[nid] = fields
                if "filled" in attrs:
                    starts.add(nid)
    return states, edges, starts


def bfs_paths(starts, edges):
    """Shortest action path from any initial state to every node."""
    q = deque(sorted(starts))
    paths: dict[str, list[str]] = {a: [] for a in starts}
    while q:
        a = q.popleft()
        for action, b in sorted(edges.get(a, [])):
            if b not in paths:
                paths[b] = paths[a] + [action]
                q.append(b)
    return paths


def base_action(action: str) -> str:
    """Normalize an action label to its operator name, dropping parameters."""
    return action.split("(", 1)[0]


def parse_tlc_witness(log_path: Path):
    """Extract the ordered action labels from a TLC counterexample log."""
    actions = []
    if not log_path.exists():
        return actions
    for line in log_path.read_text(encoding="utf-8", errors="replace").splitlines():
        m = re.match(r"^State \d+: <(.*?)(?: line \d+, col|>$)", line)
        if not m:
            continue
        label = m.group(1)
        if label == "Initial predicate" or label.startswith("Initial "):
            continue
        actions.append(label)
    return actions


def replay(actions, starts, edges):
    frontier = set(starts)
    for action in actions:
        base = base_action(action)
        nxt = set()
        for a in frontier:
            for act, b in edges.get(a, []):
                if act == action or base_action(act) == base:
                    nxt.add(b)
        frontier = nxt
        if not frontier:
            return set()
    return frontier


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("dot", type=Path)
    ap.add_argument("--probe-log", default="", help="dir with probe_<Name>.log")
    ap.add_argument("--json", default="")
    args = ap.parse_args()

    states, edges, starts = parse_graph(args.dot)
    edge_count = sum(len(v) for v in edges.values())
    print(f"graph: {len(states)} states, {edge_count} edges, {len(starts)} initial")

    no_exit = sorted(n for n in states if not edges.get(n))
    print(f"no-exit states: {len(no_exit)}")
    edge_base_count: dict[str, int] = {}
    for hops in edges.values():
        for action, _b in hops:
            base = base_action(action)
            edge_base_count[base] = edge_base_count.get(base, 0) + 1
    missing_actions = sorted(a for a in REQUIRED_ACTIONS if edge_base_count.get(a, 0) == 0)
    if missing_actions:
        print(f"FAIL: required action families have no edges: {missing_actions}")

    paths = bfs_paths(starts, edges)
    probe_logs = Path(args.probe_log) if args.probe_log else None
    results = {}
    all_probes_ok = True
    for name, pred in PROBES.items():
        targets = [n for n, s in states.items() if pred(s)]
        if not targets:
            print(f"PROBE {name:22s} NOT REACHABLE")
            all_probes_ok = False
            results[name] = {"reachable": False}
            continue
        reachable_targets = [n for n in targets if n in paths]
        if not reachable_targets:
            print(f"PROBE {name:22s} NOT REACHABLE FROM INIT")
            all_probes_ok = False
            results[name] = {"reachable": False}
            continue
        best = min((len(paths[n]), paths[n]) for n in reachable_targets)
        min_len, min_path = best
        line = f"PROBE {name:22s} reachable targets={len(reachable_targets):4d} bfs_min={min_len:2d} " \
               f"path={' '.join(min_path)}"
        tlc_note = ""
        if probe_logs:
            log = probe_logs / f"probe_{name}.log"
            seq = parse_tlc_witness(log)
            if not seq:
                tlc_note = f" | TLC witness missing ({log.name})"
                all_probes_ok = False
            else:
                frontier = replay(seq, starts, edges)
                lands = any(pred(states[n]) for n in frontier)
                minimal = len(seq) == min_len
                tlc_note = f" | TLC witness {len(seq)} steps replay={lands} " \
                           f"minimal={minimal}"
                if not lands or not minimal:
                    all_probes_ok = False
        print(line + tlc_note)
        results[name] = {"reachable": True, "targets": len(reachable_targets),
                         "bfs_min": min_len, "bfs_path": min_path}

    if args.json:
        Path(args.json).write_text(json.dumps({
            "states": len(states), "edges": edge_count, "initial": len(starts),
            "no_exit": len(no_exit), "missing_actions": missing_actions,
            "action_edges": edge_base_count, "probes": results,
        }, indent=2), encoding="utf-8")

    if no_exit:
        print("FAIL: strict graph has terminal states without an exit action")
        return 1
    if missing_actions:
        return 1
    if not all_probes_ok:
        print("FAIL: one or more probes failed independent BFS/TLC cross-check")
        return 1
    print("PASS: every state has an exit and all probes verify")
    return 0


if __name__ == "__main__":
    sys.exit(main())
