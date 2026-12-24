import contextlib
import importlib.util
import io
import json
import unittest
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).with_name("hot_path_benchmarks.py")
SPEC = importlib.util.spec_from_file_location("hot_path_benchmarks", SCRIPT)
assert SPEC and SPEC.loader
hot = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(hot)


class HotPathSelectionTests(unittest.TestCase):
    def run_cli(self, argv, stdin=""):
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr), \
                mock.patch.object(hot.sys, "stdin", io.StringIO(stdin)):
            rc = hot.main(argv)
        return rc, stdout.getvalue(), stderr.getvalue()

    def test_each_owning_package_selects_its_group(self):
        cases = {
            "server/internal/assistant/todo/projection/list.go": "todo",
            "server/internal/assistant/todolist/hotwindow.go": "todo",
            "server/internal/assistant/todo_lists.go": "todo",
            "server/internal/sessionlist/index.go": "catalog",
            "server/internal/hub/sessioncache/catalog.go": "catalog",
            "server/internal/assistant/traytell/traytell.go": "tray",
            "server/internal/assistant/tray/analysis.go": "tray",
            "server/internal/kb/disk_use.go": "kb",
            "server/internal/assistant/knowledge/kb_stats.go": "kb",
        }
        for path, group in cases.items():
            with self.subTest(path=path):
                self.assertEqual(hot.select_groups([path]), [group])

    def test_shared_count_recount_path_selects_todo_and_tray_in_stable_order(self):
        self.assertEqual(
            hot.select_groups(["server/internal/assistant/counts_view.go"]),
            ["todo", "tray"],
        )

    def test_unrelated_paths_select_nothing(self):
        paths = [
            "README.md",
            "server/internal/devices/devices.go",
            "server/internal/hub/routes.go",
            "web/src/lib/conversations.ts",
            "scripts/ci/server.sh",
        ]
        self.assertEqual(hot.select_groups(paths), [])
        self.assertEqual(hot.go_command([]), [])

    def test_command_is_bounded_to_selected_benchmark_owners(self):
        command = hot.go_command(["kb", "todo"], benchtime="1x")
        self.assertEqual(command[:2], ["go", "test"])
        self.assertIn("^TestHotPathScaleSmoke$", command)
        self.assertIn("^BenchmarkHotPathScale", command)
        self.assertIn("-benchmem", command)
        self.assertIn("-benchtime=1x", command)
        self.assertIn("./internal/kb", command)
        self.assertIn("./internal/assistant/todo/projection", command)
        self.assertIn("./internal/assistant/todolist", command)
        self.assertNotIn("./...", command)
        self.assertEqual(command[-2:], ["./internal/assistant/todo/projection", "./internal/assistant/todolist"])

    def test_plan_json_reads_changed_paths_and_includes_all_overrides(self):
        changed = "server/internal/kb/disk_use.go\n"
        rc, output, error = self.run_cli([
            "plan",
            "--changed-from", "-",
            "--json",
            "--benchtime=10x",
            "--scale=small",
            "--kb-entries=200000",
        ], stdin=changed)
        self.assertEqual(rc, 0, error)
        plan = json.loads(output)
        self.assertEqual(plan["groups"], ["kb"])
        self.assertEqual(plan["benchtime"], "10x")
        self.assertEqual(plan["environment"]["PERSONA_HOT_PATH_SCALE"], "small")
        self.assertEqual(plan["environment"]["PERSONA_KB_BENCH_ENTRIES"], "200000")
        self.assertIn("-benchtime=10x", plan["command"])
        self.assertEqual(plan["packages"], ["./internal/kb"])

    def test_human_plan_prints_benchtime_and_environment(self):
        rc, output, error = self.run_cli([
            "plan", "--group", "kb", "--benchtime=1x", "--scale=small", "--kb-entries=123",
        ])
        self.assertEqual(rc, 0, error)
        self.assertIn("Benchtime: 1x", output)
        self.assertIn("Environment: PERSONA_HOT_PATH_SCALE=small PERSONA_KB_BENCH_ENTRIES=123", output)
        self.assertIn("-benchtime=1x", output)

    def test_kb_entries_accepts_documented_boundaries_and_rejects_out_of_range_values(self):
        for value in (1, 200000):
            with self.subTest(value=value):
                rc, output, error = self.run_cli([
                    "plan", "--group", "kb", "--json", f"--kb-entries={value}",
                ])
                self.assertEqual(rc, 0, error)
                plan = json.loads(output)
                self.assertEqual(plan["environment"]["PERSONA_KB_BENCH_ENTRIES"], str(value))
        for value in (0, 200001):
            with self.subTest(value=value), contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit) as caught:
                    hot.main(["plan", "--group", "kb", f"--kb-entries={value}"])
                self.assertEqual(caught.exception.code, 2)

    def test_base_starting_with_a_dash_is_rejected_before_git(self):
        with mock.patch.object(hot.subprocess, "check_output") as git:
            rc, _, error = self.run_cli(["plan", "--base=--upload-pack=injected"])
        self.assertEqual(rc, 2)
        self.assertIn("does not start with '-'", error)
        git.assert_not_called()
        with self.assertRaises(RuntimeError):
            hot.git_changed_files("")

    def test_unknown_group_is_rejected_by_argparse_choices(self):
        with contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit) as caught:
                hot.main(["plan", "--group", "not-a-group"])
        self.assertEqual(caught.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
