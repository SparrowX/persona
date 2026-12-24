#!/usr/bin/env python3
"""Select and run the opt-in large synthetic benchmarks for four server read paths.

Nothing in scripts/ci/full.sh or the ordinary affected gate calls this file. A normal `go test` runs only the small
TestHotPathScaleSmoke cases; the large fixtures are constructed by BenchmarkHotPathScale* and measured only when this
entry point (or an equivalent explicit `go test -bench` command) is used.

Selection is deliberately path-based and narrow: an unrelated server package selects nothing, so this can be used as
the "what changed?" step before a targeted verification job. `plan` never invokes Go. `run` executes one `go test`
command for the selected owning packages from server/.
"""
from __future__ import annotations

import argparse
import fnmatch
import json
import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SERVER = ROOT / "server"
SMOKE = "^TestHotPathScaleSmoke$"
BENCH = "^BenchmarkHotPathScale"

# Prefixes name directory trees; other entries are glob patterns. The packages are the benchmark owners, including
# subpackages for hot code whose adapter entry point still lives in a controlled root package.
GROUPS = {
    "todo": {
        "packages": (
            "./internal/assistant/todo/projection",
            "./internal/assistant/todolist",
        ),
        "paths": (
            "server/internal/assistant/todo/",
            "server/internal/assistant/todolist/",
            "server/internal/assistant/todo_*",
            "server/internal/assistant/todos_*",
            "server/internal/assistant/counts_view.go",
        ),
    },
    "catalog": {
        "packages": (
            "./internal/sessionlist",
            "./internal/hub/sessioncache",
        ),
        "paths": (
            "server/internal/sessionlist/",
            "server/internal/hub/sessioncache/",
            "server/internal/hub/sessions_catalog*",
            "server/internal/hub/sessions_read.go",
        ),
    },
    "tray": {
        "packages": ("./internal/assistant/traytell",),
        "paths": (
            "server/internal/assistant/tray/",
            "server/internal/assistant/traytell/",
            "server/internal/assistant/counts_view.go",
            "server/internal/assistantwire/tray_input.go",
            "server/internal/assistantwire/conversation_tray*",
        ),
    },
    "kb": {
        "packages": ("./internal/kb",),
        "paths": (
            "server/internal/kb/",
            "server/internal/kbwire/",
            "server/internal/assistant/knowledge/",
            "server/internal/assistant/kbtools/",
        ),
    },
}
GROUP_ORDER = tuple(GROUPS)


def path_matches(path: str, patterns: tuple[str, ...]) -> bool:
    for pattern in patterns:
        if pattern.endswith("/"):
            if path.startswith(pattern):
                return True
        elif fnmatch.fnmatchcase(path, pattern):
            return True
    return False


def select_groups(changed: list[str] | tuple[str, ...]) -> list[str]:
    selected = []
    for name in GROUP_ORDER:
        patterns = GROUPS[name]["paths"]
        if any(path_matches(path, patterns) for path in changed):
            selected.append(name)
    return selected


def packages_for(groups: list[str] | tuple[str, ...]) -> list[str]:
    packages: list[str] = []
    seen: set[str] = set()
    for name in groups:
        for package in GROUPS[name]["packages"]:
            if package not in seen:
                seen.add(package)
                packages.append(package)
    return packages


def go_command(groups: list[str] | tuple[str, ...], benchtime: str = "") -> list[str]:
    packages = packages_for(groups)
    if not packages:
        return []
    command = [
        "go",
        "test",
        "-count=1",
        "-run",
        SMOKE,
        "-bench",
        BENCH,
        "-benchmem",
        "-timeout=30m",
    ]
    if benchtime:
        command.append("-benchtime=" + benchtime)
    command.extend(packages)
    return command


def environment_overrides(scale: str, kb_entries: int | None) -> dict[str, str]:
    environment = {"PERSONA_HOT_PATH_SCALE": scale}
    if kb_entries is not None:
        environment["PERSONA_KB_BENCH_ENTRIES"] = str(kb_entries)
    return environment


def git_changed_files(base: str) -> list[str]:
    if not base or base.startswith("-"):
        raise RuntimeError("--base must be a nonempty Git revision that does not start with '-'")
    try:
        merge_base = subprocess.check_output(
            ["git", "merge-base", "HEAD", base], cwd=ROOT, text=True, stderr=subprocess.PIPE
        ).strip()
        tracked = subprocess.check_output(
            ["git", "diff", "--name-only", "--no-renames", merge_base],
            cwd=ROOT,
            text=True,
            stderr=subprocess.PIPE,
        )
        untracked = subprocess.check_output(
            ["git", "ls-files", "--others", "--exclude-standard"],
            cwd=ROOT,
            text=True,
            stderr=subprocess.PIPE,
        )
    except subprocess.CalledProcessError as error:
        detail = (error.stderr or "").strip()
        raise RuntimeError(f"could not determine changed files against {base}: {detail}") from error
    return sorted({line for line in (tracked + untracked).splitlines() if line})


def read_changed_from(value: str) -> list[str]:
    if value == "-":
        text = sys.stdin.read()
    else:
        text = Path(value).read_text(encoding="utf-8")
    return [line.strip() for line in text.splitlines() if line.strip()]


def print_plan(groups: list[str], benchtime: str, scale: str, kb_entries: int | None, as_json: bool) -> None:
    command = go_command(groups, benchtime)
    environment = environment_overrides(scale, kb_entries)
    if as_json:
        print(json.dumps({
            "groups": groups,
            "packages": packages_for(groups),
            "benchtime": benchtime,
            "environment": environment,
            "command": command,
        }, indent=2))
        return
    if not groups:
        print("No hot-path benchmark group selected.")
        return
    print("Groups: " + ", ".join(groups))
    print("Packages: " + ", ".join(packages_for(groups)))
    if benchtime:
        print("Benchtime: " + benchtime)
    print("Environment: " + " ".join(f"{key}={value}" for key, value in environment.items()))
    print("Run from server/: " + " ".join(command))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", nargs="?", choices=("plan", "run"), default="plan")
    parser.add_argument("--base", default="origin/main", help="base ref for the merge-base diff (default: origin/main)")
    parser.add_argument("--changed-from", help="file of changed paths, one per line, or - for stdin")
    parser.add_argument("--group", action="append", choices=GROUP_ORDER, help="select a group explicitly; repeatable")
    parser.add_argument("--scale", choices=("large", "small"), default="large")
    parser.add_argument("--kb-entries", type=int, help="override the KB document count (1 to 200000)")
    parser.add_argument("--benchtime", default="", help="optional go test -benchtime value, for example 1x or 200ms")
    parser.add_argument("--json", action="store_true", help="print the plan as JSON")
    args = parser.parse_args(argv)

    if args.kb_entries is not None and not 1 <= args.kb_entries <= 200000:
        parser.error("--kb-entries must be from 1 to 200000")

    try:
        if args.group:
            groups = list(dict.fromkeys(args.group))
        else:
            changed = read_changed_from(args.changed_from) if args.changed_from else git_changed_files(args.base)
            groups = select_groups(changed)
    except (OSError, RuntimeError) as error:
        print(f"hot-path benchmarks: {error}", file=sys.stderr)
        return 2

    if args.action == "plan":
        print_plan(groups, args.benchtime, args.scale, args.kb_entries, args.json)
        return 0

    command = go_command(groups, args.benchtime)
    if not command:
        print("No hot-path benchmark group selected; nothing to run.")
        return 0
    environment = os.environ.copy()
    environment.update(environment_overrides(args.scale, args.kb_entries))
    print("+ " + " ".join(command), flush=True)
    completed = subprocess.run(command, cwd=SERVER, env=environment)
    return completed.returncode


if __name__ == "__main__":
    raise SystemExit(main())
