#!/usr/bin/env python3
"""Regression tests for the Wave 2 C1+C2b harness hardening.

Standard library only. The real-TLC test is skipped when Java or the pinned
tla2tools jar is unavailable; all other tests are Java-free.
"""
from __future__ import annotations

import copy
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HARNESS = Path(__file__).resolve().parents[1]
SELFTEST = HARNESS / "selftest"
sys.path.insert(0, str(HARNESS))

import anti_vacuity as av  # noqa: E402
import tlc  # noqa: E402
import trace_validator as tv  # noqa: E402

OK_OUTPUT = (
    "Model checking completed. No error has been found.\n"
    "3 states generated, 2 distinct states found, 0 states left on queue.\n"
)

SINGLE_VAR_DOT = r'''strict digraph DiskGraph {
node [shape=box,style=rounded]
0 [label="state = \"idle\"",style = filled]
0 -> 1 [label="Go",color="black",fontcolor="black"];
1 [label="state = \"busy\"",tooltip="state = \"busy\""];
}'''

MESSY_SINGLE_DOT = r'''strict digraph DiskGraph {
0 [label="state = \"idle\"\nnotAnAssignment\nbogus = \"x\"",style=filled]
0 -> 1 [label="Go"]
1 [label="not an assignment\nstate = \"busy\"",style=rounded]
2 [label="x == \"y\"",style=rounded]
}'''

CONJUNCTION_CONTINUATION_DOT = r'''strict digraph DiskGraph {
0 [label="/\\ gate = \"open\"\nholder = 1",style=filled]
0 -> 1 [label="Go"]
1 [label="/\\ gate = \"locked\"\n/\\ holder = 2"]
}'''

STYLE_DOT = r'''strict digraph DiskGraph {
0 [label="/\\ gate = \"open\"\n/\\ filled = TRUE",style=filled]
1 [label="/\\ gate = \"open\"\n/\\ status = \"fulfilled\"",style="rounded"]
2 [label="/\\ gate = \"open\"\n/\\ note = \"filled\"",tooltip="filled = TRUE"]
3 [label="/\\ gate = \"open\"",style="filled,rounded"]
4 [label="/\\ gate = \"open\"",style="rounded, bold"]
5 [label="/\\ gate = \"open\"",style=filled, shape=box]
6 [label="/\\ gate = \"open\"",style="unfilled"]
7 [label="/\\ gate = \"open\"",style="FILLED"]
8 [label="/\\ gate = \"open\"",tooltip="style=filled"]
}'''

PARTIAL_DOT = r'''strict digraph DiskGraph {
0 [label="/\\ gate = \"open\"\n/\\ holder = 0",style=filled]
0 -> 1 [label="Touch"]
1 [label="/\\ gate = \"open\"\n/\\ holder = 1"]
1 -> 2 [label="Acquire"]
2 [label="/\\ gate = \"locked\"\n/\\ holder = 2"]
2 -> 0 [label="Reset"]
}'''

ALL_INITIAL_ACTIONS_DOT = r'''strict digraph DiskGraph {
0 [label="/\\ s = \"a\"",style=filled]
1 [label="/\\ s = \"b\"",style=filled]
0 -> 1 [label="Go"]
1 -> 0 [label="Back"]
}'''

NO_ACTIONS_DOT = r'''strict digraph DiskGraph {
0 [label="/\\ s = \"a\"",style=filled]
}'''

SET_STATE_DOT = r'''strict digraph DiskGraph {
0 [label="s = {TRUE, 1}",style=filled]
0 -> 1 [label="Next"]
1 [label="s = {FALSE, 0}"]
}'''

BOOL_INT_CHANGE_DOT = r'''strict digraph DiskGraph {
0 [label="/\\ flag = TRUE",style=filled]
0 -> 1 [label="Flip"]
1 [label="/\\ flag = 1"]
1 -> 0 [label="Reset"]
}'''


def find_tla2tools() -> Path | None:
    candidates: list[Path] = []
    for key in ("TLA2TOOLS_JAR", "HARNESS_TLA2TOOLS_JAR"):
        value = os.environ.get(key)
        if value:
            candidates.append(Path(value))
    candidates.extend(
        [
            Path.home() / ".cache" / "persona-formal" / "tla2tools.jar",
            Path("/tmp/tla-tools/tla2tools.jar"),
        ]
    )
    for candidate in candidates:
        if candidate.is_file():
            return candidate
    return None


class SingleVariableStateTests(unittest.TestCase):
    def test_bare_single_variable_dot_label_parses_and_matches(self):
        graph = av.parse_graph_text(SINGLE_VAR_DOT)
        self.assertEqual(graph.states["0"], {"state": "idle"})
        self.assertEqual(graph.states["1"], {"state": "busy"})
        self.assertEqual(graph.starts, {"0"})
        self.assertEqual(graph.shortest_to({"state": "busy"}), (1, ["Go"]))
        self.assertTrue(
            av.state_matches(graph.states["1"], {"state": "busy"})
        )
        ok, reason = av.verify_probe_witness(
            graph, {"state": "busy"}, ["Go"], 1
        )
        self.assertTrue(ok, reason)
        self.assertIsNone(graph.shortest_to({"state": "missing"}))

    def test_bare_single_variable_trace_refinement(self):
        graph = av.parse_graph_text(SINGLE_VAR_DOT)
        records = [
            {"scenario": "s", "seq": 0, "actions": [], "state": {"state": "idle"}},
            {"scenario": "s", "seq": 1, "actions": ["Go"], "state": {"state": "busy"}},
        ]
        ok, reason, final, streams = tv.validate_file(records, graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 1)
        self.assertEqual(final, {"state": "busy"})

        wrong = copy.deepcopy(records)
        wrong[1]["state"] = {"state": "idle"}
        ok, reason, _final, _streams = tv.validate_file(wrong, graph)
        self.assertFalse(ok)
        self.assertIn("matches no reached graph node", reason)

    def test_non_assignment_and_continuation_lines_are_not_misparsed(self):
        graph = av.parse_graph_text(MESSY_SINGLE_DOT)
        self.assertEqual(graph.states["0"], {"state": "idle"})
        self.assertEqual(graph.states["1"], {})
        self.assertEqual(graph.states["2"], {})
        self.assertEqual(graph.starts, {"0"})

    def test_conjunction_continuation_line_is_not_misparsed(self):
        graph = av.parse_graph_text(CONJUNCTION_CONTINUATION_DOT)
        self.assertEqual(graph.states["0"], {"gate": "open"})
        self.assertEqual(graph.states["1"], {"gate": "locked", "holder": 2})


class StyleAttributeInitialNodeTests(unittest.TestCase):
    def test_only_style_attribute_tokens_mark_initial_nodes(self):
        graph = av.parse_graph_text(STYLE_DOT)
        self.assertEqual(graph.starts, {"0", "3", "5", "7"})
        self.assertNotIn("1", graph.starts)
        self.assertNotIn("2", graph.starts)
        self.assertNotIn("4", graph.starts)
        self.assertNotIn("6", graph.starts)
        self.assertNotIn("8", graph.starts)

    def test_label_or_tooltip_filled_does_not_mark_initial(self):
        dot = r'''strict digraph DiskGraph {
0 [label="/\\ filled = TRUE",tooltip="fulfilled"]
1 [label="/\\ status = \"fulfilled\"",style="rounded"]
1 -> 0 [label="Back"]
}'''
        with self.assertRaises(av.GraphError) as caught:
            av.parse_graph_text(dot)
        self.assertIn("no initial states", str(caught.exception))

    def test_quoted_style_list_tokens(self):
        attrs = av.parse_dot_attributes(',style="filled, rounded",tooltip="x, y"')
        self.assertEqual(attrs["style"], "filled, rounded")
        self.assertEqual(attrs["tooltip"], "x, y")


class StrictCollectionEqualityTests(unittest.TestCase):
    def test_bool_and_int_never_coerce_at_any_depth(self):
        cases = [
            (True, 1),
            (False, 0),
            (av.parse_value("<<TRUE>>"), [1]),
            (av.parse_value("<<FALSE>>"), [0]),
            (av.parse_value("{TRUE}"), [1]),
            (av.parse_value("{FALSE}"), [0]),
            (av.parse_value("<<<<TRUE>>, {FALSE}>>"), [[1], [0]]),
            (({"flag": True},), [{"flag": 1}]),
            ({"flag": True}, {"flag": 1}),
            ({"outer": ({"flag": False},)}, {"outer": [{"flag": 0}]}),
            (frozenset({True, 2}), [2, 1]),
            ((1,), [True]),
            (1, True),
        ]
        for node_value, observed_value in cases:
            with self.subTest(node_value=node_value, observed_value=observed_value):
                self.assertFalse(av._values_equal(node_value, observed_value))

    def test_genuine_nested_matches_still_pass(self):
        cases = [
            (av.parse_value("<<TRUE>>"), [True]),
            (av.parse_value("<<FALSE>>"), [False]),
            (av.parse_value("{TRUE}"), [True]),
            (av.parse_value("{FALSE}"), [False]),
            (av.parse_value("<<<<TRUE>>, {FALSE}>>"), [[True], [False]]),
            (({"flag": True},), [{"flag": True}]),
            ({"flag": True}, {"flag": True}),
            (frozenset({True, 2}), [2, True]),
            (frozenset({1, 2}), [2, 1]),
            (av.parse_value("<<1, 2>>"), [1, 2]),
        ]
        for node_value, observed_value in cases:
            with self.subTest(node_value=node_value, observed_value=observed_value):
                self.assertTrue(av._values_equal(node_value, observed_value))

    def test_state_matches_nested_record_bool_vs_int(self):
        self.assertFalse(
            av.state_matches(
                {"items": ({"flag": True},)},
                {"items": [{"flag": 1}]},
            )
        )
        self.assertTrue(
            av.state_matches(
                {"items": ({"flag": True},)},
                {"items": [{"flag": True}]},
            )
        )

    def test_tla_set_keeps_bool_and_int_as_distinct_elements(self):
        true_one = av.parse_value("{TRUE, 1}")
        false_zero = av.parse_value("{FALSE, 0}")
        self.assertIsInstance(true_one, av.TlaSet)
        self.assertIsInstance(false_zero, av.TlaSet)
        self.assertEqual(len(true_one), 2)
        self.assertEqual(len(false_zero), 2)
        self.assertEqual([type(item) for item in true_one], [bool, int])
        self.assertEqual([type(item) for item in false_zero], [bool, int])
        self.assertEqual(len(av.parse_value("{TRUE, TRUE}")), 1)
        self.assertEqual(len(av.parse_value("{1, 1}")), 1)
        self.assertEqual(len(av.parse_value("{TRUE, 1, TRUE}")), 2)

    def test_tla_set_matches_observed_without_bool_int_collapse(self):
        true_one = av.parse_value("{TRUE, 1}")
        false_zero = av.parse_value("{FALSE, 0}")
        for observed in ([True], [1], [True, True], [1, 1], []):
            with self.subTest(tla_set="TRUE,1", observed=observed):
                self.assertFalse(av._values_equal(true_one, observed))
        for observed in ([True, 1], [1, True]):
            with self.subTest(tla_set="TRUE,1", observed=observed):
                self.assertTrue(av._values_equal(true_one, observed))
        for observed in ([False], [0], [False, False], [0, 0], []):
            with self.subTest(tla_set="FALSE,0", observed=observed):
                self.assertFalse(av._values_equal(false_zero, observed))
        for observed in ([False, 0], [0, False]):
            with self.subTest(tla_set="FALSE,0", observed=observed):
                self.assertTrue(av._values_equal(false_zero, observed))
        self.assertFalse(av._values_equal(av.parse_value("{1}"), [1, 1]))
        self.assertTrue(av._values_equal(av.parse_value("{1}"), [1]))

    def test_nested_sets_and_sequences_match_strictly(self):
        nested = av.parse_value("<<{TRUE, 1}, {FALSE, 0}>>")
        self.assertEqual(len(nested), 2)
        self.assertTrue(av._values_equal(nested, [[True, 1], [False, 0]]))
        self.assertTrue(av._values_equal(nested, [[1, True], [0, False]]))
        self.assertFalse(av._values_equal(nested, [[True], [False]]))
        self.assertFalse(av._values_equal(nested, [[1, 1], [0, 0]]))
        self.assertFalse(av._values_equal(nested, [[True, 1], [0, 0]]))

    def test_quoted_commas_split_only_at_top_level(self):
        quoted_set = av.parse_value('{"a,b", "c"}')
        self.assertEqual(len(quoted_set), 2)
        self.assertTrue(av._values_equal(quoted_set, ["a,b", "c"]))
        self.assertTrue(av._values_equal(quoted_set, ["c", "a,b"]))
        self.assertFalse(av._values_equal(quoted_set, ["a", "b", "c"]))
        quoted_seq = av.parse_value('<<"a,b", "c">>')
        self.assertEqual(quoted_seq, ("a,b", "c"))
        self.assertTrue(av._values_equal(quoted_seq, ["a,b", "c"]))
        self.assertFalse(av._values_equal(quoted_seq, ["c", "a,b"]))

    def test_state_matches_and_trace_refinement_for_tla_sets(self):
        graph = av.parse_graph_text(SET_STATE_DOT)
        self.assertEqual(len(graph.states["0"]["s"]), 2)
        self.assertEqual(len(graph.states["1"]["s"]), 2)
        for observed, expected in (
            ([True], False),
            ([1], False),
            ([True, 1], True),
            ([1, True], True),
        ):
            with self.subTest(state="TRUE,1", observed=observed):
                self.assertEqual(
                    av.state_matches(graph.states["0"], {"s": observed}),
                    expected,
                )
        for observed, expected in (
            ([False], False),
            ([0], False),
            ([False, 0], True),
            ([0, False], True),
        ):
            with self.subTest(state="FALSE,0", observed=observed):
                self.assertEqual(
                    av.state_matches(graph.states["1"], {"s": observed}),
                    expected,
                )

        def trace(first_state, second_state):
            return [
                {"scenario": "sets", "seq": 0, "actions": [], "state": {"s": first_state}},
                {"scenario": "sets", "seq": 1, "actions": ["Next"], "state": {"s": second_state}},
            ]

        for first_state, second_state in (
            ([True, 1], [False, 0]),
            ([1, True], [0, False]),
        ):
            with self.subTest(first=first_state, second=second_state):
                ok, reason, _final, streams = tv.validate_file(
                    trace(first_state, second_state), graph
                )
                self.assertTrue(ok, reason)
                self.assertEqual(streams, 1)

        for bad_first in ([True], [1], [True, True], [1, 1]):
            with self.subTest(bad_first=bad_first):
                ok, reason, _final, _streams = tv.validate_file(
                    trace(bad_first, [False, 0]), graph
                )
                self.assertFalse(ok)
                self.assertIn("matches no reached graph node", reason)

        for bad_second in ([False], [0], [False, False], [0, 0]):
            with self.subTest(bad_second=bad_second):
                ok, reason, _final, _streams = tv.validate_file(
                    trace([True, 1], bad_second), graph
                )
                self.assertFalse(ok)
                self.assertIn("matches no reached graph node", reason)


class RelativeJarTests(unittest.TestCase):
    def test_relative_jar_and_cds_are_resolved_against_caller_cwd(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            caller = root / "caller"
            module = root / "module"
            caller.mkdir()
            shutil.copytree(SELFTEST, module)
            jar_dir = caller / "jars"
            jar_dir.mkdir()
            (jar_dir / "tla2tools.jar").write_bytes(b"not-a-real-jar")
            captured: dict = {}

            def fake_run(cmd, **kwargs):
                captured["cmd"] = cmd
                captured["kwargs"] = kwargs
                return subprocess.CompletedProcess(cmd, 0, stdout=OK_OUTPUT, stderr="")

            old_cwd = os.getcwd()
            os.chdir(caller)
            try:
                with mock.patch.dict(
                    os.environ, {"PERSONA_FORMAL_TLC_CDS": "cache/classes.jsa"}
                ), mock.patch("tlc.subprocess.run", side_effect=fake_run):
                    result = tlc.run_tlc(
                        spec=module / "LockGate.tla",
                        config=module / "cfg" / "normal.cfg",
                        jar=Path("jars/tla2tools.jar"),
                        cwd=module,
                    )
            finally:
                os.chdir(old_cwd)

            self.assertEqual(result.status, tlc.STATUS_OK)
            cmd = captured["cmd"]
            jar_arg = Path(cmd[cmd.index("-jar") + 1])
            self.assertTrue(jar_arg.is_absolute())
            self.assertEqual(jar_arg, (jar_dir / "tla2tools.jar").resolve())
            cds_arg = next(
                arg
                for arg in cmd
                if arg.startswith("-XX:ArchiveClassesAtExit=")
                or arg.startswith("-XX:SharedArchiveFile=")
            )
            self.assertIn(
                str((caller / "cache" / "classes.jsa").resolve()), cds_arg
            )
            self.assertEqual(captured["kwargs"]["cwd"], str(module.resolve()))

    def test_relative_jar_real_tlc_invocation(self):
        jar = find_tla2tools()
        if jar is None or shutil.which("java") is None:
            self.skipTest("java and pinned tla2tools.jar are required for real TLC")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            caller = root / "caller"
            module = root / "module"
            caller.mkdir()
            shutil.copytree(SELFTEST, module)
            jar_dir = caller / "jars"
            jar_dir.mkdir()
            (jar_dir / "tla2tools.jar").symlink_to(jar)

            old_cwd = os.getcwd()
            os.chdir(caller)
            try:
                result = tlc.run_tlc(
                    spec=module / "LockGate.tla",
                    config=module / "cfg" / "normal.cfg",
                    jar=Path("jars/tla2tools.jar"),
                    cwd=module,
                    timeout=60,
                )
            finally:
                os.chdir(old_cwd)
                tlc.clean_artifacts(module)

            self.assertEqual(result.status, tlc.STATUS_OK, result.output)
            self.assertIsNone(result.invariant)
            self.assertIn("No error has been found", result.output)


class SkippedTransitionTamperTests(unittest.TestCase):
    def setUp(self):
        self.graph = av.parse_graph_text(PARTIAL_DOT)

    def test_pseudo_change_rows_are_skipped_for_genuine_change(self):
        records = [
            {"scenario": "s", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": "s", "seq": 1, "actions": ["Touch"], "state": {"gate": "open"}},
            {"scenario": "s", "seq": 2, "actions": ["Acquire"], "state": {"gate": "locked", "holder": None}},
        ]
        ok, reason, _final, streams = tv.validate_file(records, self.graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 1)

        passed, detail = tv._tamper_skipped_transition(records, None, self.graph)
        self.assertTrue(passed, detail)
        self.assertIn("checkpoint 2", detail)
        self.assertIn("observed state changes at checkpoint 2", detail)

    def test_null_field_pseudo_change_alone_fails_closed(self):
        records = [
            {"scenario": "s", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": "s", "seq": 1, "actions": ["Touch"], "state": {"gate": "open", "holder": None}},
        ]
        ok, reason, _final, streams = tv.validate_file(records, self.graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 1)

        passed, detail = tv._tamper_skipped_transition(records, None, self.graph)
        self.assertFalse(passed)
        self.assertIn("fail closed", detail)
        self.assertNotIn("ACCEPTED", detail)

    def test_no_observed_change_fails_closed(self):
        records = [
            {"scenario": "s", "seq": 0, "actions": ["Touch"], "state": {"gate": "open"}},
        ]
        passed, detail = tv._tamper_skipped_transition(records, None, self.graph)
        self.assertFalse(passed)
        self.assertIn("fail closed", detail)

    def test_genuine_observed_change_selected_and_rejected(self):
        records = [
            {"scenario": "s", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": "s", "seq": 1, "actions": ["Acquire"], "state": {"gate": "locked"}},
        ]
        passed, detail = tv._tamper_skipped_transition(records, None, self.graph)
        self.assertTrue(passed, detail)
        self.assertIn("checkpoint 1", detail)

    def test_secondary_trace_used_when_primary_has_no_candidate(self):
        primary = [
            {"scenario": "p", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": "p", "seq": 1, "actions": ["Touch"], "state": {"gate": "open"}},
        ]
        secondary = [
            {"scenario": "q", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": "q", "seq": 1, "actions": ["Acquire"], "state": {"gate": "locked"}},
        ]
        passed, detail = tv._tamper_skipped_transition(primary, secondary, self.graph)
        self.assertTrue(passed, detail)
        self.assertIn("checkpoint 1", detail)

    def test_bool_int_observed_change_selects_candidate_and_passes_selftest(self):
        graph = av.parse_graph_text(BOOL_INT_CHANGE_DOT)
        records = [
            {"scenario": "bool_int", "seq": 0, "actions": [], "state": {"flag": True}},
            {"scenario": "bool_int", "seq": 1, "actions": ["Flip"], "state": {"flag": 1}},
        ]
        ok, reason, _final, streams = tv.validate_file(records, graph)
        self.assertTrue(ok, reason)
        self.assertEqual(streams, 1)

        passed, detail = tv._tamper_skipped_transition(records, None, graph)
        self.assertTrue(passed, detail)
        self.assertIn("checkpoint 1", detail)
        self.assertIn("observed state changes at checkpoint 1", detail)

        results = tv.tamper_selftest({"bool_int.jsonl": records}, graph)
        self.assertEqual([r["class"] for r in results], list(tv.TAMPER_CLASSES))
        for result in results:
            self.assertTrue(result["passed"], result)

    def test_bool_int_change_trace_cli_tamper_selftest(self):
        graph = av.parse_graph_text(BOOL_INT_CHANGE_DOT)
        records = [
            {"scenario": "bool_int", "seq": 0, "actions": [], "state": {"flag": True}},
            {"scenario": "bool_int", "seq": 1, "actions": ["Flip"], "state": {"flag": 1}},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            dot = Path(tmp) / "graph.dot"
            trace = Path(tmp) / "bool_int.jsonl"
            dot.write_text(BOOL_INT_CHANGE_DOT, encoding="utf-8")
            trace.write_text(
                "\n".join(
                    '{"scenario":"bool_int","seq":%d,"actions":%s,"state":{"flag":%s}}'
                    % (
                        row["seq"],
                        "[]" if not row["actions"] else '["Flip"]',
                        "true" if row["state"]["flag"] is True else "1",
                    )
                    for row in records
                )
                + "\n",
                encoding="utf-8",
            )
            with mock.patch("sys.stdout"):
                rc = tv.main([str(dot), str(trace), "--tamper-selftest"])
        self.assertEqual(rc, 0)


class IllegalInitialTamperTests(unittest.TestCase):
    def test_fails_closed_when_every_action_enabled_from_initial(self):
        graph = av.parse_graph_text(ALL_INITIAL_ACTIONS_DOT)
        self.assertEqual(graph.actions(), {"Go", "Back"})
        self.assertIsNone(tv._illegal_initial_action(graph))
        trace = [
            {"scenario": "s", "seq": 0, "actions": ["Go"], "state": {"s": "b"}},
        ]
        passed, detail = tv._tamper_illegal_initial_action(trace, None, graph)
        self.assertFalse(passed)
        self.assertIn("fail closed", detail)
        self.assertNotIn("__IllegalInitialAction__", detail)

        results = tv.tamper_selftest({"trace.jsonl": trace}, graph)
        illegal = next(r for r in results if r["class"] == "illegal initial action")
        self.assertFalse(illegal["passed"])
        self.assertIn("fail closed", illegal["detail"])
        self.assertNotIn("__IllegalInitialAction__", illegal["detail"])

    def test_fails_closed_when_graph_has_no_actions(self):
        graph = av.parse_graph_text(NO_ACTIONS_DOT)
        self.assertIsNone(tv._illegal_initial_action(graph))
        trace = [{"scenario": "s", "seq": 0, "actions": [], "state": {"s": "a"}}]
        passed, detail = tv._tamper_illegal_initial_action(trace, None, graph)
        self.assertFalse(passed)
        self.assertIn("graph models no actions", detail)
        self.assertIn("fail closed", detail)

    def test_genuine_non_initial_modeled_action_still_rejected(self):
        graph = av.parse_graph_text(PARTIAL_DOT)
        self.assertEqual(tv._illegal_initial_action(graph), "Acquire")
        trace = [
            {"scenario": "s", "seq": 0, "actions": [], "state": {"gate": "open", "holder": 0}},
            {"scenario": "s", "seq": 1, "actions": ["Touch"], "state": {"gate": "open"}},
            {"scenario": "s", "seq": 2, "actions": ["Acquire"], "state": {"gate": "locked"}},
        ]
        passed, detail = tv._tamper_illegal_initial_action(trace, None, graph)
        self.assertTrue(passed, detail)
        self.assertIn("action=Acquire", detail)
        self.assertIn("has no legal edge", detail)


if __name__ == "__main__":
    unittest.main()
