import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
HELPER = ROOT / "scripts" / "release" / "supersedes_args.sh"
PUBLISH = ROOT / "scripts" / "release" / "publish.sh"
CORE = ROOT / "scripts" / "release" / "core_edition.sh"

PIN_A = "6db17b5246b53ab56bfcf13290a33c09bcc5ce15"
PIN_B = "badd1b9f41a3e9be5fb6036108e12cb892a41aa4"

LOAD = r'''
source "$1"
shift
release_supersedes_load "$@" || exit $?
printf 'ARGS:%s\n' "${#RELEASE_SUPERSEDES_ARGS[@]}"
printf '%s\n' "${RELEASE_SUPERSEDES_ARGS[@]+"${RELEASE_SUPERSEDES_ARGS[@]}"}"
printf 'VERSION_ARGS:%s\n' "${#RELEASE_SUPERSEDES_VERSION_ARGS[@]}"
printf '%s\n' "${RELEASE_SUPERSEDES_VERSION_ARGS[@]+"${RELEASE_SUPERSEDES_VERSION_ARGS[@]}"}"
'''


class SupersedesArgsTest(unittest.TestCase):
    def run_load(self, version="0.26.0", channel="release", env=None):
        merged = dict(os.environ)
        # Never inherit a developer/CI setting that changes the defaults.
        merged.pop("PERSONA_RELEASE_SUPERSEDES", None)
        merged.pop("PERSONA_RELEASE_PLAN", None)
        if env:
            merged.update(env)
        proc = subprocess.run(
            ["bash", "-c", LOAD, "bash", str(HELPER), version, channel],
            env=merged, text=True, capture_output=True, timeout=30,
        )
        return proc

    def test_empty_by_default(self):
        proc = self.run_load()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("ARGS:0", proc.stdout)
        self.assertIn("VERSION_ARGS:0", proc.stdout)

    def test_environment_list_is_forwarded(self):
        proc = self.run_load(env={
            "PERSONA_RELEASE_SUPERSEDES": f"0.25.0={PIN_A}, 0.26.0={PIN_B}",
        })
        self.assertEqual(proc.returncode, 0, proc.stderr)
        lines = proc.stdout.splitlines()
        self.assertIn(f"--supersedes", lines)
        self.assertIn(f"0.25.0={PIN_A}", lines)
        self.assertIn(f"0.26.0={PIN_B}", lines)
        self.assertIn("--version", lines)
        self.assertIn("0.26.0", lines)
        self.assertIn("--channel", lines)
        self.assertIn("release", lines)

    def test_newline_and_semicolon_separated(self):
        proc = self.run_load(env={
            "PERSONA_RELEASE_SUPERSEDES": f"0.25.0={PIN_A};\n0.26.0={PIN_B}",
        })
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn(f"0.25.0={PIN_A}", proc.stdout)
        self.assertIn(f"0.26.0={PIN_B}", proc.stdout)

    def test_plan_array_is_forwarded(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan = Path(tmp) / "plan.json"
            plan.write_text(json.dumps({
                "version": "0.26.0",
                "supersedes": [f"0.25.0={PIN_A}"],
            }), encoding="utf-8")
            proc = self.run_load(env={"PERSONA_RELEASE_PLAN": str(plan)})
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn(f"0.25.0={PIN_A}", proc.stdout)

    def test_invalid_entry_fails_closed(self):
        proc = self.run_load(env={"PERSONA_RELEASE_SUPERSEDES": "not-a-pair"})
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("invalid supersedes", proc.stderr)

    def test_missing_candidate_version_fails(self):
        proc = self.run_load(version="", env={
            "PERSONA_RELEASE_SUPERSEDES": f"0.25.0={PIN_A}",
        })
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("candidate version", proc.stderr)

    def test_publish_script_wires_the_args(self):
        text = PUBLISH.read_text(encoding="utf-8")
        self.assertIn('supersedes_args.sh', text)
        self.assertIn('release_supersedes_load "$VERSION"', text)
        check_next = text.split('release check-next', 1)[1].split('; then', 1)[0]
        self.assertIn("RELEASE_SUPERSEDES_ARGS", check_next)
        self.assertIn("RELEASE_SUPERSEDES_VERSION_ARGS", check_next)
        manifest_lines = [line for line in text.splitlines() if "release manifest " in line]
        self.assertTrue(manifest_lines, "publish.sh must invoke release manifest")
        self.assertTrue(any("RELEASE_SUPERSEDES_ARGS" in line for line in manifest_lines),
                        "publish.sh manifest command must forward supersedes args")

    def test_core_edition_script_wires_the_args(self):
        text = CORE.read_text(encoding="utf-8")
        self.assertIn('supersedes_args.sh', text)
        self.assertIn('release_supersedes_load "$version" "$channel"', text)
        manifest_lines = [line for line in text.splitlines() if "release manifest " in line]
        self.assertTrue(manifest_lines, "core_edition.sh must invoke release manifest")
        self.assertTrue(any("RELEASE_SUPERSEDES_ARGS" in line for line in manifest_lines),
                        "core_edition.sh manifest command must forward supersedes args")

    def test_scripts_pass_shell_syntax(self):
        for script in (HELPER, PUBLISH, CORE):
            proc = subprocess.run(["bash", "-n", str(script)], text=True,
                                  capture_output=True, timeout=30)
            self.assertEqual(proc.returncode, 0, f"{script}: {proc.stderr}")


if __name__ == "__main__":
    unittest.main()
