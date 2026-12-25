#!/usr/bin/env python3
"""Unit tests for the L1 TLA+ anti-vacuity and trace-refinement harness.

Standard library only; no Java or tla2tools run here.
"""
from __future__ import annotations

import copy
import dataclasses
import io
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest import mock

HARNESS = Path(__file__).resolve().parents[1]
SELFTEST = HARNESS / "selftest"
sys.path.insert(0, str(HARNESS))

import anti_vacuity as av  # noqa: E402
import tlc  # noqa: E402
import trace_validator as tv  # noqa: E402

DOT_TEXT = r'''strict digraph DiskGraph {
node [shape=box,style=rounded]
nodesep=0.35;
subgraph cluster_graph {
color="white";
-7358143701804280875 [label="/\\ holder = 0\n/\\ gate = \"open\"",style = filled]
-7358143701804280875 -> -5016926302489178422 [label="Acquire",color="black",fontcolor="black"];
-5016926302489178422 [label="/\\ holder = 1\n/\\ gate = \"locked\"",tooltip="/\\ holder = 1\n/\\ gate = \"locked\""];
-5016926302489178422 -> -7358143701804280875 [label="Release",color="black",fontcolor="black"];
{rank = same; -7358143701804280875;}
{rank = same; -5016926302489178422;}
}
}'''

OK_OUTPUT = (
    "Starting...\n"
    "Computing initial states...\n"
    "Finished computing initial states: 1 distinct state generated.\n"
    "Model checking completed. No error has been found.\n"
    "3 states generated, 2 distinct states found, 0 states left on queue.\n"
)
INVARIANT_OUTPUT = (
    "Error: Invariant ProbeLocked is violated.\n"
    "Error: The behavior up to this point is:\n"
    "State 1: <Initial predicate>\n"
    '/\\ holder = 0\n/\\ gate = "open"\n\n'
    "State 2: <Acquire line 15, col 3 to line 17, col 38 of module LockGate>\n"
    '/\\ holder = 1\n/\\ gate = "locked"\n\n'
)
DEADLOCK_OUTPUT = (
    "Error: Deadlock reached.\n"
    "Error: The behavior up to this point is:\n"
    "State 1: <Initial predicate>\n"
    "x = 0\n\n"
    "State 2: <Next line 4, col 9 to line 4, col 23 of module Dead>\n"
    "x = 1\n"
)
PARSE_ERROR_OUTPUT = (
    "***Parse Error***\n"
    'Was expecting "==== or more Module body"\n'
    'Encountered "@" at line 4, column 16 and token "@@"\n'
    "Fatal errors while parsing TLA+ spec in file Broken\n"
    "Could not parse module Broken from file Broken.tla\n"
    "*** Errors: 1\n"
    "Error: Parsing or semantic analysis failed.\n"
)


def make_result(status: str, output: str = "", invariant: str | None = None, rc: int | None = 0) -> tlc.TLCResult:
    return tlc.TLCResult(
        status=status,
        invariant=invariant,
        returncode=rc,
        output=output,
        seconds=0.01,
    )


def probe_trace(*labels: str, invariant: str = "ProbeLocked") -> str:
    lines = [f"Error: Invariant {invariant} is violated.", "Error: The behavior up to this point is:"]
    for index, label in enumerate(labels, 1):
        lines.append(f"State {index}: <{label}>")
        lines.append('/\\ gate = "open"')
        lines.append("")
    return "\n".join(lines)


class TLCClassifierTests(unittest.TestCase):
    def test_ok_requires_success_marker_and_exit_zero(self):
        self.assertEqual(tlc.classify(0, OK_OUTPUT), (tlc.STATUS_OK, None))
        result = make_result(tlc.STATUS_OK, OK_OUTPUT, rc=0)
        self.assertTrue(result.ok)
        self.assertFalse(result.killed)
        self.assertFalse(result.is_error)
        self.assertEqual(tlc.classify(1, OK_OUTPUT), (tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR, None))
        self.assertEqual(
            tlc.classify(0, OK_OUTPUT + "Error: stray error\n"),
            (tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR, None),
        )
        self.assertEqual(tlc.classify(0, "no marker"), (tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR, None))

    def test_invariant_violation_names_the_invariant(self):
        status, invariant = tlc.classify(12, INVARIANT_OUTPUT)
        self.assertEqual(status, tlc.STATUS_INVARIANT_VIOLATED)
        self.assertEqual(invariant, "ProbeLocked")
        result = make_result(status, INVARIANT_OUTPUT, invariant, rc=12)
        self.assertTrue(result.killed)
        self.assertTrue(result.killed_by("ProbeLocked"))
        self.assertFalse(result.killed_by("I1_Exclusive"))
        self.assertFalse(result.is_error)
        self.assertFalse(result.ok)

    def test_deadlock_is_distinguished_from_invariant_violation(self):
        self.assertEqual(tlc.classify(11, DEADLOCK_OUTPUT), (tlc.STATUS_DEADLOCK, None))
        result = make_result(tlc.STATUS_DEADLOCK, DEADLOCK_OUTPUT, rc=11)
        self.assertTrue(result.deadlocked)
        self.assertFalse(result.killed)
        self.assertFalse(result.ok)
        self.assertEqual(
            tlc.classify(0, DEADLOCK_OUTPUT),
            (tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR, None),
        )

    def test_parse_error_is_error_never_killed(self):
        status, invariant = tlc.classify(150, PARSE_ERROR_OUTPUT)
        self.assertEqual(status, tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR)
        self.assertIsNone(invariant)
        result = make_result(status, PARSE_ERROR_OUTPUT, invariant, rc=150)
        self.assertTrue(result.is_error)
        self.assertFalse(result.killed)
        self.assertFalse(result.ok)
        self.assertFalse(result.deadlocked)

    def test_parse_error_with_embedded_invariant_text_is_still_error(self):
        polluted = (
            PARSE_ERROR_OUTPUT
            + "Error: Invariant I1_Exclusive is violated.\n"
            + "Model checking completed. No error has been found.\n"
        )
        status, invariant = tlc.classify(150, polluted)
        self.assertEqual(status, tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR)
        self.assertIsNone(invariant)
        result = make_result(status, polluted, invariant, rc=150)
        self.assertFalse(result.killed)
        self.assertTrue(result.is_error)

    def test_non_explicit_or_malformed_invariant_lines_are_not_kills(self):
        cases = [
            (12, "Invariant I1_Exclusive is violated.\n"),
            (12, "Error: Invariant  is violated.\n"),
            (12, "Error: Action property I1_Exclusive is violated.\n"),
            (12, "Error: Temporal properties were violated.\n"),
            (0, "Error: Invariant I1_Exclusive is violated.\n"),
            (
                12,
                "Error: Invariant I1_Exclusive is violated.\nError: Invariant I2_OpenFree is violated.\n",
            ),
        ]
        for returncode, output in cases:
            with self.subTest(returncode=returncode, output=output):
                status, invariant = tlc.classify(returncode, output)
                self.assertEqual(status, tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR)
                self.assertIsNone(invariant)
                result = make_result(status, output, invariant, rc=returncode)
                self.assertFalse(result.killed)
                self.assertTrue(result.is_error)

    def test_timeout_without_returncode_is_error(self):
        self.assertEqual(
            tlc.classify(None, OK_OUTPUT),
            (tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR, None),
        )

    def test_parse_state_counts(self):
        self.assertEqual(tlc.parse_state_counts(OK_OUTPUT), (3, 2))
        self.assertEqual(
            tlc.parse_state_counts("10,141 states generated, 856 distinct states found, 0 states left on queue."),
            (10141, 856),
        )
        self.assertEqual(tlc.parse_state_counts("no counts"), (None, None))


class GraphAndProbeTests(unittest.TestCase):
    def setUp(self):
        self.graph = av.parse_graph_text(DOT_TEXT)
        self.module = av.load_module(SELFTEST / "module.json")

    def test_graph_parse_and_actions(self):
        self.assertEqual(len(self.graph.states), 2)
        self.assertEqual(self.graph.edge_count, 2)
        self.assertEqual(len(self.graph.starts), 1)
        self.assertEqual(self.graph.actions(), {"Acquire", "Release"})
        self.assertEqual(self.graph.start_actions(), {"Acquire"})

    def test_bfs_shortest_paths(self):
        self.assertEqual(self.graph.shortest_to({"gate": "locked"}), (1, ["Acquire"]))
        self.assertEqual(self.graph.shortest_to({"gate": "open"}), (0, []))
        self.assertIsNone(self.graph.shortest_to({"gate": "missing"}))

    def test_replay(self):
        locked_nodes = self.graph.replay(["Acquire"])
        self.assertEqual(len(locked_nodes), 1)
        node = next(iter(locked_nodes))
        self.assertTrue(
            av.state_matches(self.graph.states[node], {"gate": "locked", "holder": 1})
        )
        self.assertEqual(self.graph.replay(["Acquire", "Release"]), self.graph.starts)
        self.assertEqual(self.graph.replay(["Release"]), set())
        self.assertEqual(self.graph.replay(["Acquire", "Acquire"]), set())
        self.assertEqual(self.graph.replay([]), self.graph.starts)

    def test_parse_tlc_witness(self):
        self.assertEqual(av.parse_tlc_witness(INVARIANT_OUTPUT), ["Acquire"])
        multi = probe_trace(
            "Initial predicate",
            "Acquire line 15, col 3 to line 17, col 38 of module LockGate",
            "Release line 21, col 3 of module LockGate",
        )
        self.assertEqual(av.parse_tlc_witness(multi), ["Acquire", "Release"])
        self.assertEqual(av.parse_tlc_witness("no states here"), [])
        self.assertEqual(av.parse_tlc_witness(probe_trace("Initial predicate")), [])
        bad_numbering = (
            "State 1: <Initial predicate>\n\n"
            "State 3: <Acquire line 15, col 3 of module LockGate>\n"
        )
        self.assertEqual(av.parse_tlc_witness(bad_numbering), [])

    def test_verify_probe_witness_valid(self):
        ok, reason = av.verify_probe_witness(self.graph, {"gate": "locked"}, ["Acquire"], 1)
        self.assertTrue(ok)
        self.assertIn("BFS-minimal", reason)

    def test_verify_probe_witness_empty_fails_closed(self):
        ok, reason = av.verify_probe_witness(self.graph, {"gate": "locked"}, [], 1)
        self.assertFalse(ok)
        self.assertIn("empty witness", reason)

    def test_verify_probe_witness_replay_mismatch_fails_closed(self):
        ok, reason = av.verify_probe_witness(self.graph, {"gate": "locked"}, ["Release"], 1)
        self.assertFalse(ok)
        self.assertIn("replay failed", reason)
        ok, reason = av.verify_probe_witness(
            self.graph, {"gate": "locked"}, ["Acquire", "Acquire"], 1
        )
        self.assertFalse(ok)
        self.assertIn("replay failed", reason)

    def test_verify_probe_witness_non_minimal_fails_closed(self):
        ok, reason = av.verify_probe_witness(
            self.graph, {"gate": "locked"}, ["Acquire", "Release", "Acquire"], 1
        )
        self.assertFalse(ok)
        self.assertIn("non-minimal witness", reason)
        ok, reason = av.verify_probe_witness(
            self.graph, {"gate": "open"}, ["Acquire", "Release"], 0
        )
        self.assertFalse(ok)
        self.assertIn("non-minimal witness", reason)

    def test_verify_probe_witness_wrong_target_fails_closed(self):
        ok, reason = av.verify_probe_witness(self.graph, {"gate": "open"}, ["Acquire"], 1)
        self.assertFalse(ok)
        self.assertIn("did not land", reason)

    def test_verify_probe_witness_empty_target_fails_closed(self):
        ok, reason = av.verify_probe_witness(self.graph, {}, ["Acquire"], 1)
        self.assertFalse(ok)
        self.assertIn("empty", reason)

    def test_check_probe_accepts_replayed_minimal_witness(self):
        output = probe_trace(
            "Initial predicate",
            "Acquire line 15, col 3 to line 17, col 38 of module LockGate",
        )
        result = make_result(tlc.STATUS_INVARIANT_VIOLATED, output, "ProbeLocked", rc=12)
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=result
        ):
            outcome = av.check_probe(
                self.graph, self.module.probes[0], self.module, Path("jar"), Path(tmp)
            )
        self.assertTrue(outcome["ok"], outcome)
        self.assertEqual(outcome["witness"], ["Acquire"])
        self.assertEqual(outcome["bfs_min"], 1)

    def test_check_probe_fails_closed_on_empty_witness(self):
        for output in ("", probe_trace("Initial predicate")):
            with self.subTest(output=output):
                result = make_result(
                    tlc.STATUS_INVARIANT_VIOLATED, output, "ProbeLocked", rc=12
                )
                with tempfile.TemporaryDirectory() as tmp, mock.patch(
                    "anti_vacuity.tlc.run_tlc", return_value=result
                ):
                    outcome = av.check_probe(
                        self.graph, self.module.probes[0], self.module, Path("jar"), Path(tmp)
                    )
                self.assertFalse(outcome["ok"])
                self.assertIn("empty witness", outcome["reason"])

    def test_check_probe_fails_closed_on_replay_mismatch(self):
        output = probe_trace(
            "Initial predicate",
            "Release line 21, col 3 to line 23, col 38 of module LockGate",
        )
        result = make_result(tlc.STATUS_INVARIANT_VIOLATED, output, "ProbeLocked", rc=12)
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=result
        ):
            outcome = av.check_probe(
                self.graph, self.module.probes[0], self.module, Path("jar"), Path(tmp)
            )
        self.assertFalse(outcome["ok"])
        self.assertIn("replay failed", outcome["reason"])

    def test_check_probe_fails_closed_on_non_minimal_witness(self):
        output = probe_trace(
            "Initial predicate",
            "Acquire line 15, col 3 to line 17, col 38 of module LockGate",
            "Release line 21, col 3 to line 23, col 38 of module LockGate",
            "Acquire line 15, col 3 to line 17, col 38 of module LockGate",
        )
        result = make_result(tlc.STATUS_INVARIANT_VIOLATED, output, "ProbeLocked", rc=12)
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=result
        ):
            outcome = av.check_probe(
                self.graph, self.module.probes[0], self.module, Path("jar"), Path(tmp)
            )
        self.assertFalse(outcome["ok"])
        self.assertIn("non-minimal witness", outcome["reason"])

    def test_check_probe_fails_closed_on_error_result_and_wrong_invariant(self):
        cases = [
            (
                make_result(
                    tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR,
                    INVARIANT_OUTPUT,
                    None,
                    rc=150,
                ),
                "did not produce an explicit invariant violation",
            ),
            (
                make_result(tlc.STATUS_OK, OK_OUTPUT, None, rc=0),
                "did not produce an explicit invariant violation",
            ),
            (
                make_result(tlc.STATUS_DEADLOCK, DEADLOCK_OUTPUT, None, rc=11),
                "did not produce an explicit invariant violation",
            ),
            (
                make_result(tlc.STATUS_INVARIANT_VIOLATED, INVARIANT_OUTPUT, "Other", rc=12),
                "expected ProbeLocked",
            ),
        ]
        for result, expected in cases:
            with self.subTest(status=result.status, invariant=result.invariant):
                with tempfile.TemporaryDirectory() as tmp, mock.patch(
                    "anti_vacuity.tlc.run_tlc", return_value=result
                ):
                    outcome = av.check_probe(
                        self.graph, self.module.probes[0], self.module, Path("jar"), Path(tmp)
                    )
                self.assertFalse(outcome["ok"])
                self.assertIn(expected, outcome["reason"])

    def test_check_probe_fails_closed_on_unreachable_target(self):
        probe = dataclasses.replace(self.module.probes[0], target={"gate": "missing"})
        with tempfile.TemporaryDirectory() as tmp:
            outcome = av.check_probe(
                self.graph, probe, self.module, Path("jar"), Path(tmp)
            )
        self.assertFalse(outcome["ok"])
        self.assertIn("unreachable", outcome["reason"])


class GateRunnerTests(unittest.TestCase):
    def setUp(self):
        self.module = av.load_module(SELFTEST / "module.json")

    def test_gate1_requires_all_three_ok(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=make_result(tlc.STATUS_OK, OK_OUTPUT, rc=0)
        ):
            report = av.run_gate1(self.module, Path("jar"), Path(tmp))
        self.assertTrue(report["ok"])
        self.assertEqual([check["name"] for check in report["checks"]], ["normal", "fault", "deadlock"])

        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc",
            return_value=make_result(tlc.STATUS_DEADLOCK, DEADLOCK_OUTPUT, rc=11),
        ):
            report = av.run_gate1(self.module, Path("jar"), Path(tmp))
        self.assertFalse(report["ok"])
        self.assertEqual(len(report["failures"]), 3)

    def test_gate1_fails_closed_on_zero_distinct_states(self):
        zero_output = (
            "Model checking completed. No error has been found.\n"
            "0 states generated, 0 distinct states found, 0 states left on queue.\n"
        )
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc",
            return_value=make_result(tlc.STATUS_OK, zero_output, rc=0),
        ):
            report = av.run_gate1(self.module, Path("jar"), Path(tmp))
        self.assertFalse(report["ok"])
        self.assertEqual(len(report["failures"]), 3)
        for check, failure in zip(report["checks"], report["failures"]):
            self.assertFalse(check["ok"])
            self.assertEqual(check["distinct"], 0)
            self.assertFalse(check["distinct_ok"])
            self.assertIn("distinct>0", check["detail"])
            self.assertIn("distinct>0", failure)

    def test_gate1_fails_closed_when_state_counts_are_missing(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc",
            return_value=make_result(
                tlc.STATUS_OK,
                "Model checking completed. No error has been found.\n",
                rc=0,
            ),
        ):
            report = av.run_gate1(self.module, Path("jar"), Path(tmp))
        self.assertFalse(report["ok"])
        self.assertEqual(len(report["failures"]), 3)
        for check in report["checks"]:
            self.assertIsNone(check["distinct"])
            self.assertFalse(check["distinct_ok"])
            self.assertIn("distinct>0", check["detail"])

    def test_gate3_ablation_requires_real_invariant_violation(self):
        valid = make_result(
            tlc.STATUS_INVARIANT_VIOLATED,
            "Error: Invariant AllSafe is violated.\n",
            "AllSafe",
            rc=12,
        )
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=valid
        ):
            self.assertTrue(av.run_gate3(self.module, Path("jar"), Path(tmp))["ok"])

        bad_results = [
            make_result(
                tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR,
                "Error: Invariant AllSafe is violated.\n",
                None,
                rc=150,
            ),
            make_result(tlc.STATUS_OK, OK_OUTPUT, None, rc=0),
            make_result(tlc.STATUS_DEADLOCK, DEADLOCK_OUTPUT, None, rc=11),
            make_result(
                tlc.STATUS_INVARIANT_VIOLATED,
                "Error: Invariant I1_Exclusive is violated.\n",
                "I1_Exclusive",
                rc=12,
            ),
        ]
        for result in bad_results:
            with self.subTest(status=result.status, invariant=result.invariant):
                with tempfile.TemporaryDirectory() as tmp, mock.patch(
                    "anti_vacuity.tlc.run_tlc", return_value=result
                ):
                    report = av.run_gate3(self.module, Path("jar"), Path(tmp))
                self.assertFalse(report["ok"])
                self.assertTrue(report["failures"])

    def test_gate3_fails_closed_without_ablation(self):
        module = dataclasses.replace(self.module, ablation=None)
        with tempfile.TemporaryDirectory() as tmp:
            report = av.run_gate3(module, Path("jar"), Path(tmp))
        self.assertFalse(report["ok"])
        self.assertIn("no ablation configured", report["failures"][0])


class MutantTests(unittest.TestCase):
    def setUp(self):
        self.module = av.load_module(SELFTEST / "module.json")
        self.spec_src = self.module.spec.read_text(encoding="utf-8")

    def test_selftest_mutants_have_exact_single_line_diff(self):
        lines = self.spec_src.splitlines()
        for mutant in self.module.mutants:
            with self.subTest(mutant=mutant.id):
                report = av.validate_single_line_mutant(
                    self.spec_src, mutant.old, mutant.new
                )
                self.assertTrue(report["ok"], report)
                self.assertEqual(report["removed_lines"], 1)
                self.assertEqual(report["added_lines"], 1)
                expected_line = next(
                    index + 1 for index, line in enumerate(lines) if mutant.old in line
                )
                self.assertEqual(report["changed_line"]["line"], expected_line)

    def test_validate_single_line_mutant_rejects_bad_mutations(self):
        cases = [
            ("multi-line old", "  /\\ gate = \"open\"\n  /\\ holder = 0", "x"),
            ("multi-line new", "  /\\ gate = \"open\"", "a\nb"),
            ("anchor absent", "NOT_IN_SPEC", "x"),
            ("anchor duplicated", "gate", "door"),
            ("identical", "  /\\ holder' = 0", "  /\\ holder' = 0"),
        ]
        for label, old, new in cases:
            with self.subTest(case=label):
                report = av.validate_single_line_mutant(self.spec_src, old, new)
                self.assertFalse(report["ok"], label)
                self.assertTrue(report["errors"])

    def test_run_single_mutant_valid_mocked(self):
        mutant = self.module.mutants[0]

        def fake_run_tlc(**kwargs):
            cfg_text = Path(kwargs["config"]).read_text(encoding="utf-8")
            if "INVARIANT I1_Exclusive" in cfg_text:
                return make_result(
                    tlc.STATUS_INVARIANT_VIOLATED,
                    "Error: Invariant I1_Exclusive is violated.\n",
                    "I1_Exclusive",
                    rc=12,
                )
            return make_result(tlc.STATUS_OK, OK_OUTPUT, rc=0)

        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", side_effect=fake_run_tlc
        ):
            row = av.run_single_mutant(
                self.module,
                mutant,
                Path("jar"),
                Path(tmp) / "build",
                Path(tmp) / "logs",
            )
            mutated_spec = (
                Path(tmp) / "build" / "mutants" / mutant.id / self.module.spec.name
            ).read_text(encoding="utf-8")
        self.assertTrue(row["ok"], row)
        self.assertEqual(row["actual_kills"], ["I1_Exclusive"])
        self.assertTrue(row["single_line_diff"])
        self.assertNotEqual(mutated_spec, self.spec_src)
        self.assertIn("  /\\ gate' = \"locked\"\n  /\\ holder' = 0", mutated_spec)

    def test_run_single_mutant_syntax_error_is_never_a_kill(self):
        mutant = self.module.mutants[0]
        result = make_result(
            tlc.STATUS_SYNTAX_OR_RUNTIME_ERROR,
            "Error: Invariant I1_Exclusive is violated.\n",
            None,
            rc=150,
        )
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=result
        ):
            row = av.run_single_mutant(
                self.module,
                mutant,
                Path("jar"),
                Path(tmp) / "build",
                Path(tmp) / "logs",
            )
        self.assertFalse(row["ok"])
        self.assertEqual(row["actual_kills"], [])
        joined = " ".join(row["errors"])
        self.assertIn("never counted as a kill", joined)
        self.assertIn("target invariant I1_Exclusive was not killed", joined)

    def test_run_single_mutant_rejects_unintended_kill(self):
        mutant = self.module.mutants[0]

        def fake_run_tlc(**kwargs):
            cfg_text = Path(kwargs["config"]).read_text(encoding="utf-8")
            if "INVARIANT I1_Exclusive" in cfg_text:
                return make_result(
                    tlc.STATUS_INVARIANT_VIOLATED,
                    "Error: Invariant I1_Exclusive is violated.\n",
                    "I1_Exclusive",
                    rc=12,
                )
            return make_result(
                tlc.STATUS_INVARIANT_VIOLATED,
                "Error: Invariant I2_OpenFree is violated.\n",
                "I2_OpenFree",
                rc=12,
            )

        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", side_effect=fake_run_tlc
        ):
            row = av.run_single_mutant(
                self.module,
                mutant,
                Path("jar"),
                Path(tmp) / "build",
                Path(tmp) / "logs",
            )
        self.assertFalse(row["ok"])
        self.assertEqual(row["actual_kills"], ["I1_Exclusive", "I2_OpenFree"])
        self.assertIn("unintended invariant kills", " ".join(row["errors"]))

    def test_run_single_mutant_rejects_survived_target_and_multiline_mutant(self):
        mutant = self.module.mutants[0]
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", return_value=make_result(tlc.STATUS_OK, OK_OUTPUT, rc=0)
        ):
            row = av.run_single_mutant(
                self.module,
                mutant,
                Path("jar"),
                Path(tmp) / "build",
                Path(tmp) / "logs",
            )
        self.assertFalse(row["ok"])
        self.assertEqual(row["actual_kills"], [])
        self.assertIn("was not killed", " ".join(row["errors"]))

        bad = dataclasses.replace(mutant, old="  /\\ gate = \"open\"\n  /\\ holder = 0", new="x")
        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc"
        ) as mocked:
            row = av.run_single_mutant(
                self.module,
                bad,
                Path("jar"),
                Path(tmp) / "build",
                Path(tmp) / "logs",
            )
        self.assertFalse(row["ok"])
        self.assertFalse(row["single_line_diff"])
        mocked.assert_not_called()

    def test_gate4_requires_each_mutant_to_kill_only_its_target(self):
        def fake_run_tlc(**kwargs):
            mutant_id = Path(kwargs["spec"]).parent.name
            cfg_text = Path(kwargs["config"]).read_text(encoding="utf-8")
            target = "I1_Exclusive" if mutant_id.startswith("M1") else "I2_OpenFree"
            if f"INVARIANT {target}" in cfg_text:
                return make_result(
                    tlc.STATUS_INVARIANT_VIOLATED,
                    f"Error: Invariant {target} is violated.\n",
                    target,
                    rc=12,
                )
            return make_result(tlc.STATUS_OK, OK_OUTPUT, rc=0)

        with tempfile.TemporaryDirectory() as tmp, mock.patch(
            "anti_vacuity.tlc.run_tlc", side_effect=fake_run_tlc
        ):
            report = av.run_gate4(
                self.module,
                Path("jar"),
                Path(tmp) / "build",
                Path(tmp) / "logs",
            )
        self.assertTrue(report["ok"], report["failures"])
        kills = {row["id"]: row["actual_kills"] for row in report["mutants"]}
        self.assertEqual(
            kills,
            {
                "M1_acquire_without_holder": ["I1_Exclusive"],
                "M2_release_leaks_holder": ["I2_OpenFree"],
            },
        )


class TraceValidatorTests(unittest.TestCase):
    def setUp(self):
        self.graph = av.parse_graph_text(DOT_TEXT)
        self.trace_a = tv.load_trace(SELFTEST / "traces" / "trace_lock_release.jsonl")
        self.trace_b = tv.load_trace(SELFTEST / "traces" / "trace_lock_once.jsonl")
        self.traces = {
            "trace_lock_release.jsonl": self.trace_a,
            "trace_lock_once.jsonl": self.trace_b,
        }

    def test_valid_single_traces_accepted(self):
        for records in (self.trace_a, self.trace_b):
            ok, reason, _final, streams = tv.validate_file(records, self.graph)
            self.assertTrue(ok, reason)
            self.assertEqual(streams, 1)

    def test_repeated_and_multi_scenario_appends_accepted(self):
        repeated = copy.deepcopy(self.trace_a) + copy.deepcopy(self.trace_a)
        ok, reason, _final, streams = tv.validate_file(repeated, self.graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 2)
        multi = copy.deepcopy(self.trace_a) + copy.deepcopy(self.trace_b)
        ok, reason, _final, streams = tv.validate_file(multi, self.graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 2)

    def test_append_acceptance_checks_all_pass(self):
        checks = tv.append_acceptance_checks(self.traces, self.graph)
        self.assertEqual(len(checks), 4)
        for check in checks:
            self.assertTrue(check["passed"], check)

    def test_tamper_selftest_runs_every_class_unconditionally(self):
        results = tv.tamper_selftest(self.traces, self.graph)
        self.assertEqual([r["class"] for r in results], list(tv.TAMPER_CLASSES))
        self.assertEqual(len(results), 8)
        for result in results:
            self.assertTrue(result["passed"], result)
        seq_gap = next(r for r in results if r["class"] == "seq gap")
        self.assertTrue(seq_gap["passed"])

    def test_seq_gap_class_always_executes(self):
        for label, traces in (
            ("long trace", {"a": self.trace_a}),
            ("single checkpoint", {"a": self.trace_a[:1]}),
            ("no traces", {}),
        ):
            with self.subTest(fixture=label):
                results = tv.tamper_selftest(traces, self.graph)
                self.assertEqual([r["class"] for r in results], list(tv.TAMPER_CLASSES))
                seq_gap = next(r for r in results if r["class"] == "seq gap")
                if label == "no traces":
                    self.assertFalse(seq_gap["passed"])
                else:
                    self.assertTrue(seq_gap["passed"], seq_gap)

    def test_illegal_initial_action_rejected(self):
        mutated = copy.deepcopy(self.trace_a)
        mutated[0]["actions"] = ["Release"]
        ok, reason, _final, _streams = tv.validate_file(mutated, self.graph)
        self.assertFalse(ok)
        self.assertIn("has no legal edge", reason)

    def test_forged_initial_state_rejected(self):
        mutated = copy.deepcopy(self.trace_a)
        mutated[0]["state"] = {"gate": "locked", "holder": 1}
        ok, reason, _final, _streams = tv.validate_file(mutated, self.graph)
        self.assertFalse(ok)
        self.assertIn("matches no reached graph node", reason)

    def test_skipped_transition_rejected(self):
        mutated = copy.deepcopy(self.trace_a)
        mutated[1]["actions"] = []
        ok, reason, _final, _streams = tv.validate_file(mutated, self.graph)
        self.assertFalse(ok)
        self.assertIn("matches no reached graph node", reason)

    def test_forged_state_rejected(self):
        mutated = copy.deepcopy(self.trace_a)
        mutated[-1]["state"] = {"gate": "__forged_value__", "holder": 0}
        ok, reason, _final, _streams = tv.validate_file(mutated, self.graph)
        self.assertFalse(ok)
        self.assertIn("matches no reached graph node", reason)

    def test_unknown_action_rejected(self):
        mutated = copy.deepcopy(self.trace_a)
        mutated[1]["actions"] = ["NoSuchAction"]
        ok, reason, _final, _streams = tv.validate_file(mutated, self.graph)
        self.assertFalse(ok)
        self.assertIn("has no legal edge", reason)

    def test_seq_gap_and_malformed_seq_rejected(self):
        mutated = copy.deepcopy(self.trace_a)
        mutated[-1]["seq"] = 9
        ok, reason, _final, _streams = tv.validate_file(mutated, self.graph)
        self.assertFalse(ok)
        self.assertIn("seq", reason)

        starts_at_one = copy.deepcopy(self.trace_a)
        for index, row in enumerate(starts_at_one, 1):
            row["seq"] = index
        ok, reason, _final, _streams = tv.validate_file(starts_at_one, self.graph)
        self.assertFalse(ok)
        self.assertIn("seq", reason)

        missing_seq = copy.deepcopy(self.trace_a)
        del missing_seq[0]["seq"]
        ok, reason, _final, _streams = tv.validate_file(missing_seq, self.graph)
        self.assertFalse(ok)
        self.assertIn("seq", reason)

    def test_interleaved_scenarios_rejected(self):
        interleaved = [
            {"scenario": "lock_release", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": None, "seq": 1, "actions": ["Acquire"], "state": {"gate": "locked", "holder": 1}},
            {"scenario": "lock_release", "seq": 2, "actions": ["Release"], "state": {"gate": "open", "holder": 0}},
        ]
        ok, reason, _final, streams = tv.validate_file(interleaved, self.graph)
        self.assertFalse(ok)
        self.assertEqual(streams, 1)
        self.assertIn("mixed scenarios", reason)

    def test_tamper_selftest_interleaved_hits_mixed_scenario_branch(self):
        results = tv.tamper_selftest(self.traces, self.graph)
        interleaved = next(r for r in results if r["class"] == "interleaved scenarios")
        self.assertTrue(interleaved["passed"], interleaved)
        self.assertIn("mixed scenarios", interleaved["detail"])

    def test_empty_file_rejected(self):
        ok, reason, _final, streams = tv.validate_file([], self.graph)
        self.assertFalse(ok)
        self.assertEqual(reason, "empty trace")
        self.assertEqual(streams, 0)

    def test_tampered_second_append_segment_rejected(self):
        bad_second = copy.deepcopy(self.trace_b)
        bad_second[0]["actions"] = ["NoSuchAction"]
        combined = copy.deepcopy(self.trace_a) + bad_second
        ok, reason, _final, streams = tv.validate_file(combined, self.graph)
        self.assertFalse(ok)
        self.assertEqual(streams, 2)
        self.assertIn("stream 1", reason)

    def test_partial_state_is_wildcard(self):
        records = [
            {"scenario": "partial", "seq": 0, "actions": [], "state": {"gate": "open"}},
            {"scenario": "partial", "seq": 1, "actions": ["Acquire"], "state": {"gate": "locked"}},
        ]
        ok, reason, _final, streams = tv.validate_file(records, self.graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 1)

    def test_load_trace_rejects_malformed_jsonl(self):
        with tempfile.TemporaryDirectory() as tmp:
            bad_json = Path(tmp) / "bad.jsonl"
            bad_json.write_text("{not json}\n", encoding="utf-8")
            with self.assertRaises(ValueError):
                tv.load_trace(bad_json)
            non_object = Path(tmp) / "non_object.jsonl"
            non_object.write_text("[1, 2, 3]\n", encoding="utf-8")
            with self.assertRaises(ValueError):
                tv.load_trace(non_object)


class ModuleDescriptorTests(unittest.TestCase):
    def test_selftest_descriptor_resolves(self):
        module = av.load_module(SELFTEST / "module.json")
        self.assertEqual(module.name, "LockGate")
        self.assertTrue(module.spec.is_file())
        self.assertEqual(module.invariants, ["I1_Exclusive", "I2_OpenFree"])
        self.assertEqual(module.mutants[0].target, "I1_Exclusive")
        self.assertEqual(module.mutants[1].target, "I2_OpenFree")
        self.assertEqual(len(module.probes), 1)
        self.assertEqual(module.ablation.expect_invariant, "AllSafe")
        self.assertEqual(len(module.mutants), 2)
        self.assertEqual(len(module.traces), 2)
        for cfg in module.configs.values():
            self.assertTrue(cfg.is_file(), cfg)
        for trace in module.traces:
            self.assertTrue(trace.is_file(), trace)

    def test_unknown_gate_is_rejected_by_cli(self):
        with tempfile.TemporaryDirectory() as tmp:
            jar = Path(tmp) / "tla2tools.jar"
            jar.write_bytes(b"not-a-real-jar")
            with redirect_stderr(io.StringIO()):
                rc = av.main(
                    [
                        "--module",
                        str(SELFTEST / "module.json"),
                        "--jar",
                        str(jar),
                        "--gates",
                        "9",
                    ]
                )
        self.assertEqual(rc, 2)


if __name__ == "__main__":
    unittest.main()
