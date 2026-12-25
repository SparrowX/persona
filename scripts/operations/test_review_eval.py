"""Tests for the maintainer-local review evaluation tool and synthetic fixtures.

Run directly:

    python3 -B scripts/operations/test_review_eval.py
"""
import contextlib
import copy
import io
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent / "test"))

import fake_exe  # noqa: E402
import pr_watch_review as review_module  # noqa: E402
import review_eval  # noqa: E402


class FixtureSuiteTests(unittest.TestCase):
    def setUp(self):
        self.fixtures = review_eval.load_fixtures()
        self.by_id = {fixture["id"]: fixture for fixture in self.fixtures}

    def test_fixture_count_mix_and_ids(self):
        self.assertEqual(len(self.fixtures), 23)
        self.assertEqual(sum(1 for fixture in self.fixtures if fixture["kind"] == "positive"), 13)
        self.assertEqual(sum(1 for fixture in self.fixtures if fixture["kind"] == "negative"), 10)
        self.assertEqual(len(self.by_id), len(self.fixtures))

    def test_fixtures_have_valid_diffs_changed_lines_and_schema(self):
        for fixture in self.fixtures:
            with self.subTest(fixture=fixture["id"]):
                added = review_eval.parse_unified_diff(fixture["diff"])
                self.assertEqual(set(added), set(fixture["changed_paths"]))
                for path, lines in fixture["changed_lines"].items():
                    self.assertEqual(added[path], set(lines), path)
                    self.assertTrue(lines, path)
                expectation = fixture["expectation"]
                self.assertLessEqual(expectation["max_p2"], 2)
                self.assertGreaterEqual(expectation["max_p2"], 0)
                for finding in fixture["stage1"].values():
                    for item in finding:
                        self.assertIn(item["line"], fixture["changed_lines"][item["path"]])
                        self.assertIn(item["category"], review_module.FINDING_CATEGORIES)
                for finding in expectation["published"]:
                    self.assertIn(finding["line"], fixture["changed_lines"][finding["path"]])

    def test_fixtures_cover_required_lenses_categories_and_scenarios(self):
        lenses = set()
        categories = set()
        repair_modes = set()
        severities = set()
        root_causes = []
        for fixture in self.fixtures:
            expectation = fixture["expectation"]
            lenses.update(expectation["lenses"])
            repair_modes.add(expectation["repair_mode"])
            if expectation["category"] is not None:
                categories.add(expectation["category"])
            if expectation["severity"] is not None:
                severities.add(expectation["severity"])
            for findings in fixture["stage1"].values():
                root_causes.extend(item.get("root_cause") for item in findings)
        self.assertEqual(lenses, set(review_module.SCAN_LENSES))
        self.assertEqual(categories, set(review_module.FINDING_CATEGORIES))
        self.assertEqual(repair_modes, {"auto", "manual", "none"})
        self.assertEqual(severities, {"P0", "P1", "P2"})

        dual = self.by_id["pos-12-same-anchor-dual-root-cause"]
        distinct_roots = {
            (item["path"], item["line"], item.get("root_cause"))
            for findings in dual["stage1"].values() for item in findings
        }
        anchors = {(path, line) for path, line, _ in distinct_roots}
        self.assertEqual(len(anchors), 1)
        self.assertGreaterEqual(len(distinct_roots), 2)
        self.assertEqual(len(dual["expectation"]["published"]), 1)

        skipped = [fixture for fixture in self.fixtures if fixture["skipped_paths"]]
        self.assertGreaterEqual(len(skipped), 2)
        for fixture in skipped:
            self.assertEqual(fixture["expectation"]["published"], [])

        manual = {fixture["expectation"]["category"] for fixture in self.fixtures
                  if fixture["expectation"]["repair_mode"] == "manual"}
        self.assertEqual(manual, set(review_module.MANUAL_REPAIR_CATEGORIES))
        auto_categories = {fixture["expectation"]["category"] for fixture in self.fixtures
                           if fixture["expectation"]["repair_mode"] == "auto"}
        self.assertTrue({"code", "test"} <= auto_categories)

        p2_fixture = self.by_id["neg-06-p2-only-suggestions"]
        self.assertTrue(p2_fixture["expectation"]["p2_capped"])
        self.assertEqual(p2_fixture["expectation"]["p2_count"], 2)
        self.assertEqual(p2_fixture["expectation"]["p2_candidates_before_cap"], 3)

        downgrade = self.by_id["neg-09-downgrade-triggers-p2-cap"]
        self.assertTrue(downgrade["expectation"]["p2_capped"])
        self.assertEqual(downgrade["expectation"]["p2_candidates_before_cap"], 3)
        self.assertEqual(downgrade["expectation"]["p2_count"], 2)

        merged_p2 = self.by_id["neg-10-same-anchor-p2-merge-not-capped"]
        self.assertFalse(merged_p2["expectation"]["p2_capped"])
        self.assertEqual(merged_p2["expectation"]["p2_candidates_before_cap"], 1)
        self.assertEqual(len(merged_p2["expectation"]["published"]), 1)

        multi = self.by_id["pos-13-multi-blocking-mixed-p0-p1"]
        self.assertEqual([item["severity"] for item in multi["expectation"]["published"]],
                         ["P0", "P1"])
        self.assertTrue(multi["expectation"]["blocking"])
        self.assertEqual(multi["expectation"]["repair_mode"], "auto")

        # Real defect sinks, not blank/import lines.
        self.assertEqual(self.by_id["pos-08-core-ui-governance-evasion"]["expectation"]["published"][0]["line"], 11)
        self.assertEqual(self.by_id["pos-12-same-anchor-dual-root-cause"]["expectation"]["published"][0]["line"], 6)

    def test_fixtures_are_sanitized_english_and_private_free(self):
        for path in sorted(review_eval.DEFAULT_FIXTURES.glob("*.json")):
            text = path.read_text(encoding="utf-8")
            with self.subTest(fixture=path.name):
                self.assertTrue(all(ord(ch) < 128 for ch in text), "fixture must be ASCII/English")
                self.assertNotRegex(text, r"[぀-ヿ㐀-䶿一-鿿가-힯]")
                self.assertNotRegex(text, r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}")
                self.assertNotRegex(text, r"\b(?:\d{1,3}\.){3}\d{1,3}\b")
                self.assertNotRegex(text, r"(?:ghp_|gho_|github_pat_|sk-|AKIA|xoxb-|Bearer |-----BEGIN)")
                self.assertNotRegex(text, r"#\d{3,}")
                self.assertNotRegex(text, r"\bsession[_-][A-Za-z0-9]{6,}")
                self.assertNotIn("nwverse", text)
                for match in re.finditer(r"https?://[^\s\"'\\]+", text):
                    self.assertTrue(match.group(0).startswith("https://example.invalid/"), match.group(0))

    def test_validation_rejects_malformed_fixtures(self):
        original = self.by_id["pos-01-lost-update-race"]
        mutations = []
        for key in ("id", "diff", "changed_lines", "stage1", "expectation"):
            broken = copy.deepcopy(original)
            del broken[key]
            mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["diff"] = "not a diff\n"
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["changed_lines"] = {"server/internal/example/queue/worker.go": [1]}
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["expectation"]["max_p2"] = 3
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["expectation"]["lenses"] = ["unknown"]
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["stage1"]["correctness"][0]["line"] = 999
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["expectation"]["published"][0]["category"] = "other"
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["diff"] = broken["diff"].replace(
            "diff --git a/server/internal/example/queue/worker.go b/server/internal/example/queue/worker.go",
            "diff --git a/server/internal/example/queue/worker.go b/server/internal/example/queue/other.go")
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["diff"] = broken["diff"].replace("--- a/server/internal/example/queue/worker.go",
                                                "--- a/server/internal/example/queue/other.go")
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["base_files"]["server/internal/example/queue/worker.go"] = "package queue\n\n// wrong base\n"
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["skipped_paths"] = ["server/internal/example/queue/worker.go"]
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["expectation"]["p2_candidates_before_cap"] = -1
        mutations.append(broken)
        broken = copy.deepcopy(original)
        broken["stage2"] = []
        mutations.append(broken)
        for index, broken in enumerate(mutations):
            with self.subTest(mutation=index):
                with self.assertRaises(review_eval.EvalError):
                    review_eval.validate_fixture(broken, "mutation-%d" % index)

    def test_fixture_diff_matches_real_git_diff_from_make_repo(self):
        for fixture in self.fixtures:
            with self.subTest(fixture=fixture["id"]):
                with tempfile.TemporaryDirectory(prefix="review-eval-git-") as directory:
                    root = Path(directory)
                    repo, base, head = review_eval._make_repo(fixture, root)
                    actual_paths = review_module.changed_paths(str(repo), base, head)
                    self.assertEqual(sorted(actual_paths), fixture["changed_paths"])
                    actual_lines = review_module.changed_lines(str(repo), base, head)
                    self.assertEqual(set(actual_lines), set(fixture["changed_paths"]))
                    for path, lines in fixture["changed_lines"].items():
                        self.assertEqual(actual_lines[path], set(lines), path)
                    env = review_eval._git_env(root)
                    zero = review_eval._git(
                        ["diff", "--unified=0", "--no-renames", base + "..." + head], repo, env)
                    parsed = review_eval.parse_unified_diff(zero)
                    self.assertEqual(
                        parsed,
                        {path: set(lines) for path, lines in fixture["changed_lines"].items()})


class OfflinePipelineTests(unittest.TestCase):
    def run_main(self, argv):
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = review_eval.main(argv)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_offline_pipeline_passes_thresholds_and_reports_metrics(self):
        code, output, stderr = self.run_main([
            "--mode", "offline-pipeline", "--min-precision", "0.95",
            "--min-recall", "0.95", "--max-fpr", "0.05",
        ])
        self.assertEqual(code, 0, output + stderr)
        self.assertIn("evaluation_scope=pipeline_conformance fixtures=23 positive=13 negative=10", output)
        self.assertIn("scope_note=offline-pipeline validates routing, chunking, Stage 2/3 transforms", output)
        self.assertIn("blocking_precision=1.000000 blocking_recall=1.000000 fpr=0.000000", output)
        self.assertIn("p2_over_limit_count=0 p2_capped_fixtures=2", output)
        self.assertIn("p2_candidates_before_cap_total=7 p2_dropped_by_cap_total=2", output)
        self.assertIn("lens_routing_accuracy=1.000000 category_accuracy=1.000000", output)
        self.assertIn("result=PASS", output)

    def test_json_report_contains_metrics_and_results(self):
        code, output, _ = self.run_main(["--mode", "offline-pipeline", "--json"])
        self.assertEqual(code, 0, output)
        report = json.loads(output)
        self.assertEqual(report["fixture_count"], 23)
        self.assertEqual(report["positive_count"], 13)
        self.assertEqual(report["negative_count"], 10)
        self.assertEqual(report["evaluation_scope"], "pipeline_conformance")
        self.assertIn("does not measure live LLM semantic detection quality", report["scope_note"])
        metrics = report["metrics"]
        self.assertEqual(metrics["blocking_precision"], 1.0)
        self.assertEqual(metrics["blocking_recall"], 1.0)
        self.assertEqual(metrics["fpr"], 0.0)
        self.assertEqual(metrics["p2_over_limit_count"], 0)
        self.assertEqual(metrics["p2_capped_fixtures"], 2)
        self.assertEqual(metrics["p2_candidates_before_cap_total"], 7)
        self.assertEqual(metrics["p2_dropped_by_cap_total"], 2)
        self.assertEqual(metrics["lens_routing_accuracy"], 1.0)
        self.assertEqual(metrics["category_accuracy"], 1.0)
        self.assertAlmostEqual(metrics["p2_mean"], 5 / 23.0)
        self.assertEqual(report["mismatches"], [])
        self.assertEqual(report["failures"], [])
        self.assertEqual(len(report["results"]), 23)

    def test_filter_selects_subset_and_rejects_unknown(self):
        code, output, _ = self.run_main([
            "--mode", "offline-pipeline", "--filter", "pos-12", "--json"])
        self.assertEqual(code, 0, output)
        report = json.loads(output)
        self.assertEqual(report["fixture_count"], 1)
        self.assertEqual(report["results"][0]["id"], "pos-12-same-anchor-dual-root-cause")
        self.assertEqual(len(report["results"][0]["actual"]), 1)
        self.assertEqual(report["results"][0]["actual"][0]["category"], "code")
        self.assertIn("(1)", report["results"][0]["actual"][0]["suggestion"])
        self.assertIn("(2)", report["results"][0]["actual"][0]["suggestion"])
        code, _, stderr = self.run_main(["--filter", "no-such-fixture"])
        self.assertEqual(code, 2)
        self.assertIn("no fixtures match filter", stderr)

    def test_p2_cap_fixture_publishes_at_most_two_notes(self):
        code, output, _ = self.run_main([
            "--mode", "offline-pipeline", "--filter", "neg-06", "--json"])
        self.assertEqual(code, 0, output)
        report = json.loads(output)
        result = report["results"][0]
        self.assertEqual(len(result["actual"]), 2)
        self.assertTrue(all(item["severity"] == "P2" for item in result["actual"]))
        self.assertEqual(result["p2_candidates_before_cap"], 3)
        self.assertEqual(result["p2_dropped_by_cap"], 1)
        self.assertEqual(report["metrics"]["p2_over_limit_count"], 0)
        self.assertEqual(report["metrics"]["p2_capped_fixtures"], 1)

    def test_downgrade_triggers_p2_cap_with_exact_cap_counts(self):
        code, output, _ = self.run_main([
            "--mode", "offline-pipeline", "--filter", "neg-09", "--json"])
        self.assertEqual(code, 0, output)
        report = json.loads(output)
        result = report["results"][0]
        self.assertEqual(result["mismatches"], [])
        self.assertEqual([item["severity"] for item in result["actual"]], ["P2", "P2"])
        self.assertEqual(result["p2_candidates_before_cap"], 3)
        self.assertEqual(result["p2_dropped_by_cap"], 1)
        self.assertEqual(report["metrics"]["p2_capped_fixtures"], 1)
        self.assertEqual(report["metrics"]["p2_candidates_before_cap_total"], 3)
        self.assertEqual(report["metrics"]["p2_dropped_by_cap_total"], 1)

    def test_same_anchor_p2_merge_is_not_counted_as_cap(self):
        code, output, _ = self.run_main([
            "--mode", "offline-pipeline", "--filter", "neg-10", "--json"])
        self.assertEqual(code, 0, output)
        report = json.loads(output)
        result = report["results"][0]
        self.assertEqual(result["mismatches"], [])
        self.assertEqual(len(result["actual"]), 1)
        self.assertEqual(result["actual"][0]["severity"], "P2")
        self.assertIn("strings.Builder", result["actual"][0]["summary"])
        self.assertIn("fmt.Sprintf", result["actual"][0]["summary"])
        self.assertEqual(result["p2_candidates_before_cap"], 1)
        self.assertEqual(result["p2_dropped_by_cap"], 0)
        self.assertEqual(report["metrics"]["p2_capped_fixtures"], 0)

    def test_multi_blocking_mixed_p0_p1_fixture(self):
        code, output, _ = self.run_main([
            "--mode", "offline-pipeline", "--filter", "pos-13", "--json"])
        self.assertEqual(code, 0, output)
        report = json.loads(output)
        result = report["results"][0]
        self.assertEqual(result["mismatches"], [])
        self.assertEqual([(item["severity"], item["category"]) for item in result["actual"]],
                         [("P0", "code"), ("P1", "code")])
        self.assertEqual(report["metrics"]["blocking_tp"], 2)
        self.assertEqual(report["metrics"]["blocking_precision"], 1.0)
        self.assertEqual(report["metrics"]["blocking_recall"], 1.0)

    def test_empty_fixture_set_metrics(self):
        metrics = review_eval.compute_metrics([], [])
        self.assertEqual(metrics["blocking_precision"], 1.0)
        self.assertEqual(metrics["blocking_recall"], 1.0)
        self.assertEqual(metrics["fpr"], 0.0)
        self.assertEqual(metrics["p2_mean"], 0.0)
        self.assertEqual(metrics["lens_routing_accuracy"], 0.0)
        self.assertEqual(metrics["category_accuracy"], 1.0)
        self.assertEqual(metrics["category_total"], 0)

    def test_category_accuracy_denominator_includes_all_expected_published(self):
        fixture = {
            "kind": "positive",
            "expectation": {
                "published": [
                    {"path": "a.go", "line": 1, "severity": "P1", "category": "code"},
                    {"path": "b.go", "line": 2, "severity": "P1", "category": "test"},
                ],
                "lenses": ["correctness"],
                "max_p2": 2,
            },
        }
        run = {
            "actual": [{"path": "a.go", "line": 1, "severity": "P1", "category": "code",
                        "summary": "x", "suggestion": "y"}],
            "meta": {"actual_lenses": ["correctness"],
                     "p2_candidates_before_cap": 0, "p2_dropped_by_cap": 0},
        }
        metrics = review_eval.compute_metrics([fixture], [run])
        self.assertEqual(metrics["category_total"], 2)
        self.assertEqual(metrics["category_correct"], 1)
        self.assertEqual(metrics["category_accuracy"], 0.5)

    def test_fixture_expectation_mismatch_fails_offline_pipeline(self):
        fixture = json.loads(
            (review_eval.DEFAULT_FIXTURES / "pos-01-lost-update-race.json").read_text(encoding="utf-8"))
        fixture["expectation"]["published"][0]["summary_contains"] = ["this token is absent"]
        with tempfile.TemporaryDirectory(prefix="review-eval-mismatch-") as directory:
            path = Path(directory) / "pos-01-lost-update-race.json"
            path.write_text(json.dumps(fixture), encoding="utf-8")
            code, output, _ = self.run_main([
                "--mode", "offline-pipeline", "--fixtures", directory])
        self.assertEqual(code, 1, output)
        self.assertIn("MISMATCH pos-01-lost-update-race", output)
        self.assertIn("result=FAIL", output)

    def test_threshold_failures_return_nonzero_and_name_the_metric(self):
        metrics = {
            "blocking_precision": 0.5, "blocking_recall": 0.5, "fpr": 0.25,
        }
        failures = review_eval.threshold_failures(metrics, 0.95, 0.95, 0.05)
        self.assertEqual(len(failures), 3)
        self.assertIn("precision", failures[0])
        self.assertIn("recall", failures[1])
        self.assertIn("FPR", failures[2])
        with mock.patch.object(review_eval, "run_evaluation",
                               return_value=([], dict(metrics, p2_mean=0.0,
                                                      p2_over_limit_count=0,
                                                      p2_capped_fixtures=0,
                                                      p2_candidates_before_cap_total=0,
                                                      p2_dropped_by_cap_total=0,
                                                      lens_routing_accuracy=0.0,
                                                      category_accuracy=0.0), [])):
            code, output, _ = self.run_main([
                "--mode", "offline-pipeline", "--min-precision", "0.95",
                "--min-recall", "0.95", "--max-fpr", "0.05"])
        self.assertEqual(code, 1, output)
        self.assertIn("FAIL blocking precision", output)
        self.assertIn("result=FAIL", output)

    def test_live_cli_uses_real_review_with_fake_reviewer_subprocess(self):
        fixture = json.loads(
            (review_eval.DEFAULT_FIXTURES / "pos-01-lost-update-race.json").read_text(encoding="utf-8"))
        with tempfile.TemporaryDirectory(prefix="review-eval-live-") as directory:
            root = Path(directory)
            responses = root / "responses.json"
            responses.write_text(json.dumps({
                "stage1": fixture["stage1"], "stage2": fixture["stage2"]}), encoding="utf-8")
            log = root / "calls.jsonl"
            state = root / "state.json"
            state.write_text(json.dumps({"stage2": 0}), encoding="utf-8")
            script = fake_exe.write(root / "fake-reviewer", fake_exe.PYTHON + r'''
import json, os, re, sys
from pathlib import Path
prompt = sys.stdin.read()
responses = json.loads(Path(os.environ["REVIEW_EVAL_FAKE_RESPONSES"]).read_text())
state_path = Path(os.environ["REVIEW_EVAL_FAKE_STATE"])
state = json.loads(state_path.read_text())
record = {
    "argv": sys.argv[1:],
    "cwd": os.getcwd(),
    "has_file": os.path.isfile("server/internal/example/queue/worker.go"),
    "has_git": os.path.isdir(".git"),
    "prompt": prompt,
}
with open(os.environ["REVIEW_EVAL_FAKE_LOG"], "a") as handle:
    handle.write(json.dumps(record) + "\n")
if "adversarial verifier" in prompt or "Verify the candidate finding" in prompt:
    index = state["stage2"]
    state["stage2"] = index + 1
    state_path.write_text(json.dumps(state))
    findings = [responses["stage2"][index]]
else:
    match = re.search(r"under the (\w+) specialist scan lens", prompt)
    findings = responses["stage1"].get(match.group(1), [])
print(json.dumps({
    "subtype": "success", "is_error": False, "permission_denials": [],
    "result": "", "structured_output": {"findings": findings},
}))
''')
            env = {
                "REVIEW_EVAL_FAKE_RESPONSES": str(responses),
                "REVIEW_EVAL_FAKE_LOG": str(log),
                "REVIEW_EVAL_FAKE_STATE": str(state),
            }
            with mock.patch.dict(os.environ, env):
                code, output, stderr = self.run_main([
                    "--mode", "live-cli", "--filter", "pos-01-lost-update-race",
                    "--reviewer-command", str(script), "--timeout-seconds", "60", "--json",
                    "--min-precision", "0.95", "--min-recall", "0.95", "--max-fpr", "0.05",
                ])
            self.assertEqual(code, 0, output + stderr)
            report = json.loads(output)
            self.assertEqual(report["fixture_count"], 1)
            self.assertEqual(report["evaluation_scope"], "model_live")
            self.assertEqual(report["metrics"]["blocking_precision"], 1.0)
            self.assertEqual(report["metrics"]["blocking_recall"], 1.0)
            self.assertEqual(report["metrics"]["fpr"], 0.0)
            calls = [json.loads(line) for line in log.read_text().splitlines()]
            self.assertEqual([("adversarial verifier" in call["prompt"]) for call in calls],
                             [False, True])
            for call in calls:
                self.assertTrue(call["has_file"])
                self.assertTrue(call["has_git"])
                self.assertIn("--tools", call["argv"])
                self.assertEqual(call["argv"][call["argv"].index("--tools") + 1], "Read,Grep,Glob")
            self.assertIn("under the correctness specialist scan lens", calls[0]["prompt"])

    def test_live_cli_reviewer_failure_returns_nonzero(self):
        code, _, stderr = self.run_main([
            "--mode", "live-cli", "--filter", "pos-01", "--timeout-seconds", "60",
            "--reviewer-command", "/nonexistent/reviewer-binary",
        ])
        self.assertEqual(code, 2)
        self.assertIn("live-cli review failed", stderr)

    def test_invalid_thresholds_are_rejected(self):
        with contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit) as caught:
                review_eval.main(["--min-precision", "1.5"])
        self.assertEqual(caught.exception.code, 2)


if __name__ == "__main__":
    unittest.main(verbosity=2)
