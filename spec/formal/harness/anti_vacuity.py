#!/usr/bin/env python3
"""Reusable four-gate anti-vacuity runner for bounded TLA+ modules.

Gates (C1):
  1. Base TLC runs: normal, fault and deadlock configs all finish `ok`.
  2. State graph: parse TLC's DOT export, check required actions, BFS-reach
     every probe target, parse each TLC probe witness, replay it over the
     legal graph, and require exact BFS-minimal length. An empty witness, a
     replay miss, or len(witness) != BFS minimum all fail closed.
  3. Ablation: a weakened constant/invariant config must produce a real
     `invariant_violated` naming the expected invariant, never a syntax or
     runtime error.
  4. Single-line mutant matrix: each mutant must differ from the canonical
     spec on exactly one line, kill its directed target invariant, and kill
     no unrelated invariant. Parse/syntax errors are never counted as kills.

Usage:
  anti_vacuity.py --module module.json --jar tla2tools.jar \
      [--build-dir DIR] [--gates 1,2,3,4] [--json out.json]

The module descriptor is a JSON file; see spec/formal/harness/README.md.
Standard library only.
"""
from __future__ import annotations

import argparse
import difflib
import json
import re
import sys
from collections import defaultdict, deque
from dataclasses import dataclass
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import tlc  # noqa: E402

NODE_START_RE = re.compile(r"^(-?\d+)\s+\[label=\"")
EDGE_START_RE = re.compile(r"^(-?\d+) -> (-?\d+) \[label=\"")
FIELD_RE = re.compile(r"^/\\\s+([A-Za-z_][A-Za-z0-9_]*)\s*=(?!=)\s*(.*)$")
BARE_FIELD_RE = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)\s*=(?!=)\s*(.*)$")
STATE_LINE_RE = re.compile(r"^State (\d+): <(.*)>\s*$")
MUTANT_ID_RE = re.compile(r"^[A-Za-z0-9_.-]+$")


class GraphError(ValueError):
    """The exported DOT graph is missing, empty or malformed."""


class ModuleError(ValueError):
    """The module descriptor JSON is missing required or well-formed fields."""


@dataclass
class StateGraph:
    """Parsed TLC state graph with independent BFS and replay helpers."""

    states: dict[str, dict[str, object]]
    edges: dict[str, list[tuple[str, str]]]
    starts: set[str]

    @property
    def edge_count(self) -> int:
        return sum(len(hops) for hops in self.edges.values())

    def actions(self) -> set[str]:
        found: set[str] = set()
        for hops in self.edges.values():
            for action, _target in hops:
                found.add(base_action(action))
        return found

    def start_actions(self) -> set[str]:
        found: set[str] = set()
        for start in self.starts:
            for action, _target in self.edges.get(start, []):
                found.add(base_action(action))
        return found

    def targets(self, observed: dict) -> list[str]:
        return sorted(n for n, fields in self.states.items() if state_matches(fields, observed))

    def bfs_paths(self) -> dict[str, tuple[int, list[str]]]:
        """Shortest action sequence from any initial state to every reachable node."""
        paths: dict[str, tuple[int, list[str]]] = {n: (0, []) for n in sorted(self.starts)}
        queue = deque(sorted(self.starts))
        while queue:
            node = queue.popleft()
            distance, path = paths[node]
            for action, target in sorted(self.edges.get(node, [])):
                if target not in paths:
                    paths[target] = (distance + 1, path + [base_action(action)])
                    queue.append(target)
        return paths

    def shortest_to(self, observed: dict) -> tuple[int, list[str]] | None:
        """Return (minimum_steps, one_shortest_path) or None when unreachable."""
        paths = self.bfs_paths()
        candidates = [paths[n] for n in self.targets(observed) if n in paths]
        if not candidates:
            return None
        return min(candidates, key=lambda item: (item[0], item[1]))

    def replay(self, actions: list[str]) -> set[str]:
        """Replay an action sequence from every initial state; empty means illegal."""
        frontier = set(self.starts)
        for action in actions or []:
            base = base_action(str(action))
            nxt: set[str] = set()
            for node in frontier:
                for edge_action, target in self.edges.get(node, []):
                    if base_action(edge_action) == base:
                        nxt.add(target)
            frontier = nxt
            if not frontier:
                return set()
        return frontier


def base_action(action: str) -> str:
    """Normalize an action label to its operator name, dropping parameters."""
    return str(action).split("(", 1)[0].strip()


def _values_equal(node_value: object, observed_value: object) -> bool:
    """Strict recursive equality; booleans never coerce to integers at any depth."""
    if isinstance(node_value, bool) or isinstance(observed_value, bool):
        return (
            isinstance(node_value, bool)
            and isinstance(observed_value, bool)
            and node_value == observed_value
        )
    if node_value is None or observed_value is None:
        return node_value is None and observed_value is None
    if isinstance(node_value, (int, float)) and isinstance(observed_value, (int, float)):
        return node_value == observed_value
    if isinstance(node_value, str) or isinstance(observed_value, str):
        return (
            isinstance(node_value, str)
            and isinstance(observed_value, str)
            and node_value == observed_value
        )
    if isinstance(node_value, (frozenset, set, TlaSet)):
        if not isinstance(observed_value, (list, tuple, set, frozenset, TlaSet)):
            return False
        node_items = list(node_value)
        observed_items = list(observed_value)
        if len(node_items) != len(observed_items):
            return False
        used = [False] * len(observed_items)
        for item in node_items:
            for index, candidate in enumerate(observed_items):
                if not used[index] and _values_equal(item, candidate):
                    used[index] = True
                    break
            else:
                return False
        return True
    if isinstance(node_value, (tuple, list)):
        if not isinstance(observed_value, (tuple, list)):
            return False
        if len(node_value) != len(observed_value):
            return False
        return all(
            _values_equal(left, right)
            for left, right in zip(node_value, observed_value)
        )
    if isinstance(node_value, dict):
        if not isinstance(observed_value, dict):
            return False
        node_items = list(node_value.items())
        observed_items = list(observed_value.items())
        if len(node_items) != len(observed_items):
            return False
        used = [False] * len(observed_items)
        for key, value in node_items:
            for index, (observed_key, observed_entry) in enumerate(observed_items):
                if (
                    not used[index]
                    and _values_equal(key, observed_key)
                    and _values_equal(value, observed_entry)
                ):
                    used[index] = True
                    break
            else:
                return False
        return True
    return node_value == observed_value


class TlaSet:
    """Immutable TLA+ set that keeps bool and int elements distinct.

    Python's frozenset collapses ``True`` with ``1`` and ``False`` with ``0``
    because they hash and compare equal. TLA+ values keep them distinct, so
    the graph parser stores sets in this container and deduplicates with the
    strict recursive comparator.
    """

    __slots__ = ("_items",)

    def __init__(self, items: object = ()) -> None:
        unique: list[object] = []
        for item in items:  # type: ignore[union-attr]
            if not any(_values_equal(item, existing) for existing in unique):
                unique.append(item)
        self._items = tuple(unique)

    def __iter__(self):
        return iter(self._items)

    def __len__(self) -> int:
        return len(self._items)

    def __contains__(self, item: object) -> bool:
        return any(_values_equal(item, existing) for existing in self._items)

    def __repr__(self) -> str:
        return "TlaSet(" + ", ".join(repr(item) for item in self._items) + ")"

    def __eq__(self, other: object) -> bool:
        if isinstance(other, TlaSet):
            return _values_equal(self, other)
        return NotImplemented


def state_matches(node_fields: dict, observed: dict) -> bool:
    """True when every observed field exists in the node with the same value.

    Fields absent from `observed` are unobserved wildcards.
    """
    if not isinstance(observed, dict) or not isinstance(node_fields, dict):
        return False
    for key, value in observed.items():
        if key not in node_fields:
            return False
        if not _values_equal(node_fields[key], value):
            return False
    return True


def read_quoted(line: str, start: int) -> tuple[str, int]:
    """Read a DOT quoted string beginning at line[start] == '\"'."""
    i = start + 1
    out: list[str] = []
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


_DOT_TOKEN_STOP = set(" \t\r\n,;[]=")


def _read_dot_token(text: str, start: int) -> tuple[str, int]:
    if start >= len(text):
        return "", start
    if text[start] == '"':
        return read_quoted(text, start)
    i = start
    while i < len(text) and text[i] not in _DOT_TOKEN_STOP:
        i += 1
    return text[start:i], i


def parse_dot_attributes(text: str) -> dict[str, str]:
    """Parse a DOT attribute list with quoted and unquoted values."""
    attrs: dict[str, str] = {}
    i = 0
    n = len(text)
    while i < n:
        while i < n and text[i] in " \t\r\n,;[":
            i += 1
        if i >= n or text[i] == "]":
            break
        key, next_i = _read_dot_token(text, i)
        if not key:
            i = max(next_i, i + 1)
            continue
        i = next_i
        j = i
        while j < n and text[j] in " \t\r\n":
            j += 1
        value = ""
        if j < n and text[j] == "=":
            j += 1
            while j < n and text[j] in " \t\r\n":
                j += 1
            value, i = _read_dot_token(text, j)
        else:
            i = j
        if key in attrs:
            if attrs[key] and value:
                attrs[key] = attrs[key] + "," + value
            elif value:
                attrs[key] = value
        else:
            attrs[key] = value
    return attrs


def parse_edge(line: str) -> tuple[str, str, str] | None:
    match = EDGE_START_RE.match(line)
    if not match:
        return None
    action, _ = read_quoted(line, match.end() - 1)
    return match.group(1), match.group(2), action


def unescape_dot_label(raw: str) -> str:
    out: list[str] = []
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


def split_node_line(line: str) -> tuple[str, str, str] | None:
    match = NODE_START_RE.match(line)
    if not match:
        return None
    node_id = match.group(1)
    start = match.end()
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
    j = 0
    while j < len(rest):
        if rest[j] == '"':
            _, j = read_quoted(rest, j)
            continue
        if rest[j] == "]":
            break
        j += 1
    attrs = rest[:j]
    return node_id, raw_label, attrs


def _split_top_level(text: str, delimiter: str = ",") -> list[str]:
    """Split `text` on `delimiter` outside quotes and nested containers."""
    parts: list[str] = []
    start = 0
    depth = 0
    in_string = False
    i = 0
    n = len(text)
    while i < n:
        ch = text[i]
        if in_string:
            if ch == "\\" and i + 1 < n:
                i += 2
                continue
            if ch == '"':
                in_string = False
            i += 1
            continue
        if ch == '"':
            in_string = True
            i += 1
            continue
        if ch == "<" and i + 1 < n and text[i + 1] == "<":
            depth += 1
            i += 2
            continue
        if ch == ">" and i + 1 < n and text[i + 1] == ">":
            if depth > 0:
                depth -= 1
            i += 2
            continue
        if ch in "{[":
            depth += 1
        elif ch in "}]":
            if depth > 0:
                depth -= 1
        elif ch == "(":
            depth += 1
        elif ch == ")":
            if depth > 0:
                depth -= 1
        elif ch == delimiter and depth == 0:
            part = text[start:i].strip()
            if part:
                parts.append(part)
            start = i + 1
        i += 1
    part = text[start:].strip()
    if part:
        parts.append(part)
    return parts


def parse_value(text: str) -> object:
    text = text.strip()
    if text == "TRUE":
        return True
    if text == "FALSE":
        return False
    if text == "null":
        return None
    if len(text) >= 2 and text[0] == '"' and text[-1] == '"':
        return text[1:-1]
    if text.startswith("{") and text.endswith("}"):
        inner = text[1:-1].strip()
        if not inner:
            return TlaSet()
        return TlaSet(parse_value(part) for part in _split_top_level(inner))
    if text.startswith("<<") and text.endswith(">>"):
        inner = text[2:-2].strip()
        if not inner:
            return ()
        return tuple(parse_value(part) for part in _split_top_level(inner))
    try:
        return int(text)
    except ValueError:
        return text


def parse_graph_text(text: str) -> StateGraph:
    """Parse TLC's `-dump dot,actionlabels` graph with an independent parser."""
    states: dict[str, dict[str, object]] = {}
    starts: set[str] = set()
    edges: dict[str, list[tuple[str, str]]] = defaultdict(list)
    for raw_line in text.splitlines():
        line = raw_line.strip()
        edge = parse_edge(line)
        if edge:
            source, target, action = edge
            edges[source].append((action, target))
            continue
        parsed_node = split_node_line(line)
        if parsed_node:
            node_id, raw_label, attrs = parsed_node
            fields: dict[str, object] = {}
            bare_allowed = True
            for raw_field in unescape_dot_label(raw_label).splitlines():
                stripped = raw_field.strip()
                if not stripped:
                    continue
                field_match = FIELD_RE.match(stripped)
                if field_match:
                    fields[field_match.group(1)] = parse_value(field_match.group(2))
                    bare_allowed = False
                    continue
                if bare_allowed:
                    bare_match = BARE_FIELD_RE.match(stripped)
                    if bare_match:
                        fields[bare_match.group(1)] = parse_value(bare_match.group(2))
                    bare_allowed = False
            states[node_id] = fields
            attr_map = parse_dot_attributes(attrs)
            style_tokens = {
                token.strip().lower()
                for token in attr_map.get("style", "").split(",")
                if token.strip()
            }
            if "filled" in style_tokens:
                starts.add(node_id)
    if not states:
        raise GraphError("graph has no states")
    if not starts:
        raise GraphError("graph has no initial states (no filled node)")
    for source, hops in edges.items():
        if source not in states:
            raise GraphError(f"edge source {source} is not a node in the graph")
        for _action, target in hops:
            if target not in states:
                raise GraphError(f"edge target {target} is not a node in the graph")
    return StateGraph(states=states, edges=dict(edges), starts=starts)


def parse_graph(path: Path | str) -> StateGraph:
    graph_path = Path(path)
    try:
        text = graph_path.read_text(encoding="utf-8", errors="replace")
    except OSError as exc:
        raise GraphError(f"cannot read graph DOT {graph_path}: {exc}") from exc
    return parse_graph_text(text)


def _action_from_label(label: str) -> str:
    label = label.strip()
    if not label:
        return ""
    match = re.match(r"^(.+?)\s+line\s+\d+,\s*col\s+\d+", label)
    if match:
        return match.group(1).strip()
    if label.startswith("<") or label.endswith(">"):
        return ""
    return label


def parse_tlc_witness(output_or_path: str | Path) -> list[str]:
    """Extract ordered transition action labels from a TLC counterexample.

    Returns [] when the trace is absent, starts at no initial state, or has
    non-contiguous state numbering. An empty list is treated as a failure by
    the probe verifier.
    """
    if isinstance(output_or_path, Path):
        try:
            text = output_or_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            return []
    else:
        text = str(output_or_path)
    text = tlc.clean_output(text)
    entries: list[tuple[int, str]] = []
    for line in text.splitlines():
        match = STATE_LINE_RE.match(line.strip())
        if not match:
            continue
        entries.append((int(match.group(1)), match.group(2).strip()))
    if not entries:
        return []
    numbers = [number for number, _label in entries]
    if numbers != list(range(1, len(entries) + 1)):
        return []
    actions: list[str] = []
    for _number, label in entries:
        if label == "Initial predicate" or label.startswith("Initial "):
            continue
        action = _action_from_label(label)
        if not action:
            return []
        actions.append(action)
    return actions


def verify_probe_witness(
    graph: StateGraph,
    target: dict,
    seq: list[str],
    min_len: int | None,
) -> tuple[bool, str]:
    """Fail-closed verification of one TLC reachability witness.

    An empty witness, a witness that cannot replay over the exported graph, a
    replay that does not land on the target, or a length different from the
    BFS minimum all fail.
    """
    if not isinstance(target, dict) or not target:
        return False, "probe target predicate is empty"
    if not seq:
        return False, "empty witness"
    if min_len is None or min_len < 0:
        return False, "probe target is not reachable from any initial state"
    frontier = graph.replay(seq)
    if not frontier:
        return False, f"witness replay failed: {seq!r} has no legal path in the exported graph"
    landed = [node for node in frontier if state_matches(graph.states[node], target)]
    if not landed:
        return False, f"witness replay did not land on probe target {target}"
    if len(seq) != min_len:
        return False, f"non-minimal witness: {len(seq)} step(s), BFS minimum is {min_len}"
    return True, f"witness replays over {len(seq)} legal step(s) and is BFS-minimal"


@dataclass(frozen=True)
class ProbeSpec:
    name: str
    cfg: Path
    invariant: str
    target: dict


@dataclass(frozen=True)
class AblationSpec:
    cfg: Path
    expect_invariant: str


@dataclass(frozen=True)
class MutantSpec:
    id: str
    old: str
    new: str
    target: str
    expect_kills: tuple[str, ...]


@dataclass
class ModuleSpec:
    root: Path
    path: Path
    name: str
    spec: Path
    configs: dict[str, Path]
    invariants: list[str]
    required_actions: list[str]
    probes: list[ProbeSpec]
    ablation: AblationSpec | None
    invariant_cfg: str | None
    mutants: list[MutantSpec]
    traces: list[Path]
    workers: int = 1
    timeout: int = 120
    java: str = "java"
    java_args: tuple[str, ...] = ("-XX:+UseParallelGC",)


def _path_field(root: Path, value: object, label: str) -> Path:
    if not isinstance(value, str) or not value:
        raise ModuleError(f"{label} must be a non-empty path string")
    path = Path(value)
    return path if path.is_absolute() else (root / path)


def load_module(path: Path | str) -> ModuleSpec:
    """Load and validate a module descriptor JSON file."""
    module_path = Path(path).resolve()
    root = module_path.parent
    try:
        data = json.loads(module_path.read_text(encoding="utf-8"))
    except OSError as exc:
        raise ModuleError(f"cannot read module descriptor {module_path}: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise ModuleError(f"invalid JSON in {module_path}: {exc}") from exc
    if not isinstance(data, dict):
        raise ModuleError("module descriptor must be a JSON object")
    name = data.get("name")
    if not isinstance(name, str) or not name.strip():
        raise ModuleError("module descriptor needs a non-empty name")
    spec = _path_field(root, data.get("spec"), "spec")

    raw_configs = data.get("configs", {})
    if not isinstance(raw_configs, dict):
        raise ModuleError("configs must be an object of name -> path")
    configs: dict[str, Path] = {}
    for key, value in raw_configs.items():
        if not isinstance(key, str) or not key:
            raise ModuleError("configs keys must be non-empty strings")
        configs[key] = _path_field(root, value, f"configs.{key}")

    raw_invariants = data.get("invariants", [])
    if not isinstance(raw_invariants, list) or any(not isinstance(i, str) or not i for i in raw_invariants):
        raise ModuleError("invariants must be a list of non-empty strings")
    if len(set(raw_invariants)) != len(raw_invariants):
        raise ModuleError("invariants must be unique")
    invariants = list(raw_invariants)

    raw_required = data.get("required_actions", [])
    if not isinstance(raw_required, list) or any(not isinstance(a, str) or not a for a in raw_required):
        raise ModuleError("required_actions must be a list of non-empty strings")
    required_actions = list(raw_required)

    raw_probes = data.get("probes", [])
    if not isinstance(raw_probes, list):
        raise ModuleError("probes must be a list")
    probes: list[ProbeSpec] = []
    for index, raw_probe in enumerate(raw_probes):
        if not isinstance(raw_probe, dict):
            raise ModuleError(f"probes[{index}] must be an object")
        probe_name = raw_probe.get("name")
        if not isinstance(probe_name, str) or not probe_name:
            raise ModuleError(f"probes[{index}].name must be a non-empty string")
        cfg = _path_field(root, raw_probe.get("cfg"), f"probes[{index}].cfg")
        invariant = raw_probe.get("invariant", f"Probe{probe_name}")
        if not isinstance(invariant, str) or not invariant:
            raise ModuleError(f"probes[{index}].invariant must be a non-empty string")
        target = raw_probe.get("target")
        if not isinstance(target, dict) or not target:
            raise ModuleError(f"probes[{index}].target must be a non-empty object")
        probes.append(ProbeSpec(name=probe_name, cfg=cfg, invariant=invariant, target=dict(target)))

    raw_ablation = data.get("ablation")
    ablation: AblationSpec | None = None
    if raw_ablation is not None:
        if not isinstance(raw_ablation, dict):
            raise ModuleError("ablation must be an object")
        expect_invariant = raw_ablation.get("expect_invariant")
        if not isinstance(expect_invariant, str) or not expect_invariant:
            raise ModuleError("ablation.expect_invariant must be a non-empty string")
        ablation = AblationSpec(
            cfg=_path_field(root, raw_ablation.get("cfg"), "ablation.cfg"),
            expect_invariant=expect_invariant,
        )

    invariant_cfg = data.get("invariant_cfg")
    if invariant_cfg is not None and not isinstance(invariant_cfg, str):
        raise ModuleError("invariant_cfg must be a string when present")

    raw_mutants = data.get("mutants", [])
    if not isinstance(raw_mutants, list):
        raise ModuleError("mutants must be a list")
    mutants: list[MutantSpec] = []
    for index, raw_mutant in enumerate(raw_mutants):
        if not isinstance(raw_mutant, dict):
            raise ModuleError(f"mutants[{index}] must be an object")
        mutant_id = raw_mutant.get("id")
        if not isinstance(mutant_id, str) or not MUTANT_ID_RE.match(mutant_id) or mutant_id in (".", ".."):
            raise ModuleError(f"mutants[{index}].id must match {MUTANT_ID_RE.pattern} and not be . or ..")
        old = raw_mutant.get("old")
        new = raw_mutant.get("new")
        target_inv = raw_mutant.get("target")
        if not isinstance(old, str) or not isinstance(new, str):
            raise ModuleError(f"mutants[{index}].old and .new must be strings")
        if not isinstance(target_inv, str) or not target_inv:
            raise ModuleError(f"mutants[{index}].target must be a non-empty string")
        expect_raw = raw_mutant.get("expect_kills", [target_inv])
        if not isinstance(expect_raw, list) or any(not isinstance(i, str) or not i for i in expect_raw):
            raise ModuleError(f"mutants[{index}].expect_kills must be a list of non-empty strings")
        mutants.append(
            MutantSpec(
                id=mutant_id,
                old=old,
                new=new,
                target=target_inv,
                expect_kills=tuple(expect_raw),
            )
        )

    raw_traces = data.get("traces", [])
    if not isinstance(raw_traces, list):
        raise ModuleError("traces must be a list")
    traces = [_path_field(root, value, f"traces[{index}]") for index, value in enumerate(raw_traces)]

    workers = data.get("workers", 1)
    timeout = data.get("timeout", 120)
    if not isinstance(workers, int) or isinstance(workers, bool) or workers < 1:
        raise ModuleError("workers must be a positive integer")
    if not isinstance(timeout, int) or isinstance(timeout, bool) or timeout < 1:
        raise ModuleError("timeout must be a positive integer")
    raw_java_args = data.get("java_args", ["-XX:+UseParallelGC"])
    if not isinstance(raw_java_args, list) or any(not isinstance(a, str) for a in raw_java_args):
        raise ModuleError("java_args must be a list of strings")

    return ModuleSpec(
        root=root,
        path=module_path,
        name=name,
        spec=spec,
        configs=configs,
        invariants=invariants,
        required_actions=required_actions,
        probes=probes,
        ablation=ablation,
        invariant_cfg=invariant_cfg,
        mutants=mutants,
        traces=traces,
        workers=workers,
        timeout=timeout,
        java_args=tuple(raw_java_args),
    )


def _run_kwargs(module: ModuleSpec, jar: Path, timeout: int | None, log_path: Path) -> dict:
    return {
        "jar": jar,
        "cwd": module.root,
        "timeout": timeout if timeout is not None else module.timeout,
        "java": module.java,
        "java_args": module.java_args,
        "workers": module.workers,
        "log_path": log_path,
    }


def run_gate1(module: ModuleSpec, jar: Path, logs_dir: Path, timeout: int | None = None) -> dict:
    """Gate 1: normal, fault and deadlock configs finish ok with distinct > 0."""
    checks: list[dict] = []
    failures: list[str] = []
    for config_name in ("normal", "fault", "deadlock"):
        cfg = module.configs.get(config_name)
        if cfg is None or not cfg.is_file():
            detail = f"missing configs.{config_name} ({cfg})"
            checks.append({"name": config_name, "ok": False, "detail": detail})
            failures.append(f"{config_name}: {detail}")
            continue
        result = tlc.run_tlc(
            spec=module.spec,
            config=cfg,
            **_run_kwargs(module, jar, timeout, logs_dir / f"gate1-{config_name}.log"),
        )
        generated, distinct = tlc.parse_state_counts(result.output)
        distinct_ok = isinstance(distinct, int) and distinct > 0
        ok = (
            result.status == tlc.STATUS_OK
            and result.invariant is None
            and distinct_ok
        )
        if ok:
            detail = (
                f"status=ok rc={result.returncode} generated={generated} "
                f"distinct={distinct} {result.seconds:.2f}s"
            )
        else:
            if result.status == tlc.STATUS_OK and result.invariant is None:
                detail = (
                    f"expected ok with distinct>0, got distinct={distinct} "
                    f"generated={generated} rc={result.returncode} {result.seconds:.2f}s"
                )
            else:
                detail = (
                    f"expected ok, got status={result.status} invariant={result.invariant} "
                    f"rc={result.returncode} distinct={distinct} {result.seconds:.2f}s"
                )
            failures.append(f"{config_name}: {detail}")
        checks.append(
            {
                "name": config_name,
                "ok": ok,
                "detail": detail,
                "status": result.status,
                "invariant": result.invariant,
                "returncode": result.returncode,
                "seconds": round(result.seconds, 3),
                "generated": generated,
                "distinct": distinct,
                "distinct_ok": distinct_ok,
                "log": result.log_path,
            }
        )
    return {
        "gate": 1,
        "name": "base TLC runs (normal/fault/deadlock)",
        "ok": not failures,
        "checks": checks,
        "failures": failures,
    }


def check_probe(
    graph: StateGraph,
    probe: ProbeSpec,
    module: ModuleSpec,
    jar: Path,
    logs_dir: Path,
    timeout: int | None = None,
) -> dict:
    """Run one reachability probe and verify its witness fail-closed."""
    base = {
        "name": f"probe {probe.name}",
        "ok": False,
        "target": probe.target,
        "invariant": probe.invariant,
        "bfs_min": None,
        "bfs_path": [],
        "witness": [],
        "witness_len": 0,
        "reason": "",
    }
    shortest = graph.shortest_to(probe.target)
    if shortest is None:
        base["reason"] = f"probe target {probe.target} is unreachable from any initial state"
        base["detail"] = base["reason"]
        return base
    min_len, min_path = shortest
    base["bfs_min"] = min_len
    base["bfs_path"] = min_path
    if not probe.cfg.is_file():
        base["reason"] = f"probe config not found: {probe.cfg}"
        base["detail"] = base["reason"]
        return base
    log_path = logs_dir / f"gate2-probe-{probe.name}.log"
    result = tlc.run_tlc(
        spec=module.spec,
        config=probe.cfg,
        **_run_kwargs(module, jar, timeout, log_path),
    )
    base.update(
        {
            "status": result.status,
            "violated_invariant": result.invariant,
            "returncode": result.returncode,
            "seconds": round(result.seconds, 3),
            "log": result.log_path,
        }
    )
    if result.status != tlc.STATUS_INVARIANT_VIOLATED:
        base["reason"] = (
            f"probe run did not produce an explicit invariant violation: "
            f"status={result.status} invariant={result.invariant} rc={result.returncode}"
        )
        base["detail"] = base["reason"]
        return base
    if result.invariant != probe.invariant:
        base["reason"] = (
            f"probe violated invariant {result.invariant}, expected {probe.invariant}"
        )
        base["detail"] = base["reason"]
        return base
    seq = parse_tlc_witness(result.output)
    base["witness"] = seq
    base["witness_len"] = len(seq)
    ok, reason = verify_probe_witness(graph, probe.target, seq, min_len)
    base["ok"] = ok
    base["reason"] = reason
    if ok:
        base["detail"] = (
            f"BFS min={min_len} path={min_path} witness={seq} "
            f"({reason}) {result.seconds:.2f}s"
        )
    else:
        base["detail"] = (
            f"BFS min={min_len} path={min_path} witness={seq} FAILED: {reason}"
        )
    return base


def run_gate2(
    module: ModuleSpec,
    jar: Path,
    build_dir: Path,
    logs_dir: Path,
    timeout: int | None = None,
) -> tuple[StateGraph | None, dict]:
    """Gate 2: export the state graph, then verify every probe witness."""
    checks: list[dict] = []
    failures: list[str] = []
    dot_path = Path(build_dir) / "graph.dot"
    cfg = module.configs.get("graph")
    if cfg is None or not cfg.is_file():
        detail = f"missing configs.graph ({cfg})"
        checks.append({"name": "graph", "ok": False, "detail": detail})
        failures.append(detail)
        return None, {
            "gate": 2,
            "name": "state graph + reachability probes",
            "ok": False,
            "checks": checks,
            "failures": failures,
            "graph_dot": str(dot_path),
        }
    try:
        if dot_path.exists():
            dot_path.unlink()
    except OSError:
        pass
    log_path = logs_dir / "gate2-graph.log"
    result = tlc.run_tlc(
        spec=module.spec,
        config=cfg,
        dump_dot=dot_path,
        **_run_kwargs(module, jar, timeout, log_path),
    )
    if result.status != tlc.STATUS_OK:
        detail = (
            f"graph dump failed: status={result.status} invariant={result.invariant} "
            f"rc={result.returncode} {result.seconds:.2f}s"
        )
        checks.append({"name": "graph", "ok": False, "detail": detail, "log": result.log_path})
        failures.append(detail)
        return None, {
            "gate": 2,
            "name": "state graph + reachability probes",
            "ok": False,
            "checks": checks,
            "failures": failures,
            "graph_dot": str(dot_path),
        }
    if not dot_path.is_file() or dot_path.stat().st_size == 0:
        detail = "graph dump produced no non-empty DOT file"
        checks.append({"name": "graph", "ok": False, "detail": detail, "log": result.log_path})
        failures.append(detail)
        return None, {
            "gate": 2,
            "name": "state graph + reachability probes",
            "ok": False,
            "checks": checks,
            "failures": failures,
            "graph_dot": str(dot_path),
        }
    try:
        graph = parse_graph(dot_path)
    except GraphError as exc:
        detail = f"graph DOT parse failed: {exc}"
        checks.append({"name": "graph", "ok": False, "detail": detail, "log": result.log_path})
        failures.append(detail)
        return None, {
            "gate": 2,
            "name": "state graph + reachability probes",
            "ok": False,
            "checks": checks,
            "failures": failures,
            "graph_dot": str(dot_path),
        }
    missing_actions = sorted(
        base_action(action) for action in module.required_actions if base_action(action) not in graph.actions()
    )
    unreachable = sorted(set(graph.states) - set(graph.bfs_paths()))
    graph_errors: list[str] = []
    if missing_actions:
        graph_errors.append(f"required actions have no edges: {missing_actions}")
    if unreachable:
        graph_errors.append(f"graph states unreachable from initial states: {unreachable[:5]}")
    graph_ok = not graph_errors
    if graph_ok:
        detail = (
            f"{len(graph.states)} states, {graph.edge_count} edges, "
            f"{len(graph.starts)} initial state(s)"
        )
    else:
        detail = "; ".join(graph_errors)
        failures.append(f"graph: {detail}")
    checks.append(
        {
            "name": "graph",
            "ok": graph_ok,
            "detail": detail,
            "states": len(graph.states),
            "edges": graph.edge_count,
            "initial": len(graph.starts),
            "log": result.log_path,
            "dot": str(dot_path),
        }
    )

    if not module.probes:
        detail = "no probes configured (Gate 2 fails closed)"
        checks.append({"name": "probes", "ok": False, "detail": detail})
        failures.append(detail)
    for probe in module.probes:
        probe_result = check_probe(graph, probe, module, jar, logs_dir, timeout)
        checks.append(probe_result)
        if not probe_result["ok"]:
            failures.append(f"{probe_result['name']}: {probe_result['detail']}")

    return graph, {
        "gate": 2,
        "name": "state graph + reachability probes",
        "ok": not failures,
        "checks": checks,
        "failures": failures,
        "graph_dot": str(dot_path),
    }


def run_gate3(
    module: ModuleSpec,
    jar: Path,
    logs_dir: Path,
    timeout: int | None = None,
) -> dict:
    """Gate 3: ablation must produce a real invariant violation."""
    checks: list[dict] = []
    failures: list[str] = []
    ablation = module.ablation
    if ablation is None:
        detail = "no ablation configured (Gate 3 fails closed)"
        checks.append({"name": "ablation", "ok": False, "detail": detail})
        failures.append(detail)
        return {"gate": 3, "name": "ablation", "ok": False, "checks": checks, "failures": failures}
    if not ablation.cfg.is_file():
        detail = f"ablation config not found: {ablation.cfg}"
        checks.append({"name": "ablation", "ok": False, "detail": detail})
        failures.append(detail)
        return {"gate": 3, "name": "ablation", "ok": False, "checks": checks, "failures": failures}
    log_path = logs_dir / "gate3-ablation.log"
    result = tlc.run_tlc(
        spec=module.spec,
        config=ablation.cfg,
        **_run_kwargs(module, jar, timeout, log_path),
    )
    reasons: list[str] = []
    if result.status == tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR:
        reasons.append(
            f"ablation run was a syntax/runtime error (never an invariant kill): "
            f"rc={result.returncode}"
        )
    elif result.status != tlc.STATUS_INVARIANT_VIOLATED:
        reasons.append(
            f"expected explicit invariant_violated, got status={result.status} rc={result.returncode}"
        )
    elif result.invariant is None or not result.invariant.strip():
        reasons.append("invariant violation did not name the violated invariant")
    elif result.invariant != ablation.expect_invariant:
        reasons.append(
            f"violated invariant {result.invariant}, expected {ablation.expect_invariant}"
        )
    ok = not reasons
    if ok:
        detail = (
            f"status=invariant_violated invariant={result.invariant} "
            f"rc={result.returncode} {result.seconds:.2f}s"
        )
    else:
        detail = "; ".join(reasons)
        failures.append(f"ablation: {detail}")
    checks.append(
        {
            "name": "ablation",
            "ok": ok,
            "detail": detail,
            "status": result.status,
            "invariant": result.invariant,
            "returncode": result.returncode,
            "seconds": round(result.seconds, 3),
            "log": result.log_path,
        }
    )
    return {"gate": 3, "name": "ablation", "ok": ok, "checks": checks, "failures": failures}


def validate_single_line_mutant(spec_src: str, old: str, new: str) -> dict:
    """Verify that `old -> new` changes exactly one line of the spec."""
    errors: list[str] = []
    if not isinstance(old, str) or not old:
        errors.append("old must be a non-empty string")
    if not isinstance(new, str) or not new:
        errors.append("new must be a non-empty string")
    if isinstance(old, str) and ("\n" in old or "\r" in old):
        errors.append("old must be a single line")
    if isinstance(new, str) and ("\n" in new or "\r" in new):
        errors.append("new must be a single line")
    if not errors:
        if old == new:
            errors.append("old and new are identical")
        occurrences = spec_src.count(old)
        if occurrences != 1:
            errors.append(f"old anchor occurs {occurrences} times (need exactly 1)")
    if errors:
        return {
            "ok": False,
            "errors": errors,
            "removed_lines": 0,
            "added_lines": 0,
            "diff": [],
        }
    mutated = spec_src.replace(old, new, 1)
    old_lines = spec_src.splitlines()
    new_lines = mutated.splitlines()
    if len(old_lines) != len(new_lines):
        errors.append(
            f"mutation changed line count ({len(old_lines)} -> {len(new_lines)})"
        )
    changed = [
        index for index, (before, after) in enumerate(zip(old_lines, new_lines)) if before != after
    ]
    if len(changed) != 1:
        errors.append(f"expected exactly 1 changed line, found {len(changed)}")
    diff = list(
        difflib.unified_diff(
            old_lines, new_lines, fromfile="canonical", tofile="mutant", lineterm=""
        )
    )
    removed = [line[1:] for line in diff if line.startswith("-") and not line.startswith("---")]
    added = [line[1:] for line in diff if line.startswith("+") and not line.startswith("+++")]
    if len(removed) != 1 or len(added) != 1:
        errors.append(
            f"expected a 1-line diff, got removed={len(removed)} added={len(added)}"
        )
    changed_line: dict = {}
    if len(changed) == 1:
        index = changed[0]
        before, after = old_lines[index], new_lines[index]
        changed_line = {"line": index + 1, "before": before, "after": after}
        if old not in before or new not in after:
            errors.append("changed line does not contain the declared anchors")
        if after != before.replace(old, new, 1):
            errors.append("changed line is not the exact single replacement")
    return {
        "ok": not errors,
        "errors": errors,
        "removed_lines": len(removed),
        "added_lines": len(added),
        "changed_line": changed_line,
        "diff": diff,
    }


def run_single_mutant(
    module: ModuleSpec,
    mutant: MutantSpec,
    jar: Path,
    build_dir: Path,
    logs_dir: Path,
    timeout: int | None = None,
) -> dict:
    """Run one isolated single-line mutant against every declared invariant."""
    row: dict = {
        "id": mutant.id,
        "target": mutant.target,
        "expect_kills": list(mutant.expect_kills),
        "ok": False,
        "errors": [],
        "invariants": {},
        "actual_kills": [],
        "single_line_diff": False,
        "diff": [],
    }
    if not module.spec.is_file():
        row["errors"].append(f"spec not found: {module.spec}")
        return row
    spec_src = module.spec.read_text(encoding="utf-8")
    if mutant.target not in module.invariants:
        row["errors"].append(f"target {mutant.target} is not declared in module.invariants")
    expected = set(mutant.expect_kills) if mutant.expect_kills else {mutant.target}
    if expected != {mutant.target}:
        row["errors"].append(
            f"mutant must declare exactly its single directed target {mutant.target}, "
            f"got {sorted(expected)}"
        )
    if module.invariant_cfg is None:
        row["errors"].append("module.invariant_cfg template is required for Gate 4")
    elif "{invariant}" not in module.invariant_cfg:
        row["errors"].append("module.invariant_cfg template must contain {invariant}")
    if not module.invariants:
        row["errors"].append("module.invariants is empty")

    diff_report = validate_single_line_mutant(spec_src, mutant.old, mutant.new)
    row["single_line_diff"] = diff_report["ok"]
    row["diff"] = diff_report["diff"]
    if not diff_report["ok"]:
        row["errors"].extend(diff_report["errors"])
        return row
    if row["errors"]:
        return row

    mutated = spec_src.replace(mutant.old, mutant.new, 1)
    mut_dir = Path(build_dir) / "mutants" / mutant.id
    mut_dir.mkdir(parents=True, exist_ok=True)
    tlc.clean_artifacts(mut_dir)
    spec_file = mut_dir / module.spec.name
    spec_file.write_text(mutated, encoding="utf-8")
    mut_logs = Path(logs_dir) / "mutants" / mutant.id
    assert module.invariant_cfg is not None
    errors: list[str] = []
    for index, invariant in enumerate(module.invariants):
        cfg_file = mut_dir / f"cfg_{index}.cfg"
        cfg_file.write_text(
            module.invariant_cfg.replace("{invariant}", invariant), encoding="utf-8"
        )
        result = tlc.run_tlc(
            spec=spec_file,
            config=cfg_file,
            **_run_kwargs(module, jar, timeout, mut_logs / f"{invariant}.log"),
        )
        killed = result.killed_by(invariant)
        if result.status == tlc.STATUS_INVARIANT_VIOLATED:
            if result.invariant != invariant:
                errors.append(
                    f"{invariant}: TLC reported invariant {result.invariant} instead of {invariant}"
                )
        elif result.status != tlc.STATUS_OK:
            errors.append(
                f"{invariant}: invalid TLC outcome status={result.status} "
                f"rc={result.returncode} (never counted as a kill)"
            )
        row["invariants"][invariant] = {
            "status": result.status,
            "invariant": result.invariant,
            "killed": killed,
            "returncode": result.returncode,
            "seconds": round(result.seconds, 3),
            "log": result.log_path,
        }
    tlc.clean_artifacts(mut_dir)

    actual = sorted(
        invariant for invariant, info in row["invariants"].items() if info["killed"]
    )
    row["actual_kills"] = actual
    if mutant.target not in actual:
        errors.append(f"target invariant {mutant.target} was not killed (actual kills: {actual})")
    unintended = sorted(set(actual) - {mutant.target})
    if unintended:
        errors.append(f"unintended invariant kills: {unintended}")
    if set(actual) != expected:
        errors.append(f"expected kills {sorted(expected)}, got actual kills {actual}")
    row["errors"].extend(errors)
    row["ok"] = not row["errors"]
    return row


def run_gate4(
    module: ModuleSpec,
    jar: Path,
    build_dir: Path,
    logs_dir: Path,
    timeout: int | None = None,
) -> dict:
    """Gate 4: single-line mutant kill matrix."""
    checks: list[dict] = []
    failures: list[str] = []
    mutants: list[dict] = []
    if not module.mutants:
        failures.append("no mutants configured (Gate 4 fails closed)")
    for mutant in module.mutants:
        row = run_single_mutant(module, mutant, jar, build_dir, logs_dir, timeout)
        mutants.append(row)
        if row["ok"]:
            detail = (
                f"target={mutant.target} actual_kills={row['actual_kills']} "
                f"single_line_diff=True"
            )
        else:
            detail = (
                f"target={mutant.target} actual_kills={row['actual_kills']} "
                f"single_line_diff={row['single_line_diff']} errors={row['errors']}"
            )
            failures.append(f"{mutant.id}: {'; '.join(row['errors'])}")
        checks.append({"name": mutant.id, "ok": row["ok"], "detail": detail, "mutant": row})
    return {
        "gate": 4,
        "name": "single-line mutant matrix",
        "ok": not failures,
        "checks": checks,
        "failures": failures,
        "mutants": mutants,
    }


def _print_gate(report: dict) -> None:
    print(f"== Gate {report['gate']}: {report['name']} ==")
    for check in report["checks"]:
        mark = "PASS" if check["ok"] else "FAIL"
        print(f"  [{mark}] {check['name']}: {check['detail']}")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0] if __doc__ else "")
    parser.add_argument("--module", required=True, type=Path)
    parser.add_argument("--jar", required=True, type=Path)
    parser.add_argument("--build-dir", type=Path, default=None)
    parser.add_argument("--gates", default="1,2,3,4")
    parser.add_argument("--json", type=Path, default=None)
    args = parser.parse_args(argv)

    try:
        module = load_module(args.module)
    except ModuleError as exc:
        print(f"FAIL: cannot load module descriptor: {exc}", file=sys.stderr)
        return 2
    if not args.jar.is_file():
        print(f"FAIL: tla2tools jar not found: {args.jar}", file=sys.stderr)
        return 2
    selected: list[int] = []
    for token in args.gates.split(","):
        token = token.strip()
        if token not in {"1", "2", "3", "4"}:
            print(f"FAIL: unknown gate {token!r}", file=sys.stderr)
            return 2
        if int(token) not in selected:
            selected.append(int(token))
    build_dir = args.build_dir.resolve() if args.build_dir else (module.root / "build").resolve()
    logs_dir = build_dir / "logs"
    logs_dir.mkdir(parents=True, exist_ok=True)

    reports: dict[str, dict] = {}
    ok = True
    if 1 in selected:
        report = run_gate1(module, args.jar, logs_dir)
        reports["gate1"] = report
        _print_gate(report)
        ok = ok and report["ok"]
    if 2 in selected:
        _graph, report = run_gate2(module, args.jar, build_dir, logs_dir)
        reports["gate2"] = report
        _print_gate(report)
        ok = ok and report["ok"]
    if 3 in selected:
        report = run_gate3(module, args.jar, logs_dir)
        reports["gate3"] = report
        _print_gate(report)
        ok = ok and report["ok"]
    if 4 in selected:
        report = run_gate4(module, args.jar, build_dir, logs_dir)
        reports["gate4"] = report
        _print_gate(report)
        ok = ok and report["ok"]

    if args.json is not None:
        args.json.parent.mkdir(parents=True, exist_ok=True)
        args.json.write_text(
            json.dumps({"module": module.name, "ok": ok, "gates": reports}, indent=2) + "\n",
            encoding="utf-8",
        )
    if ok:
        print(f"GATES OK ({len(selected)}/{len(selected)} gates green)")
        return 0
    print(f"GATES FAILED ({len(selected)} requested)")
    return 1


if __name__ == "__main__":
    sys.exit(main())
