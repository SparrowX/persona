#!/usr/bin/env python3
"""Maintainer-local offline evaluation for the semantic PR review pipeline.

This tool is not part of hosted CI. It runs the repository's own
``pr_watch_review`` pipeline over synthetic, sanitized, English fixtures in
``scripts/operations/review_eval_fixtures/`` and reports blocking precision,
blocking recall, false-positive rate, P2 noise, lens routing accuracy and
category accuracy.

Two modes are supported:

* ``offline-pipeline`` (default) creates a temporary local Git repository per
  fixture and runs the real ``pr_watch_review.review()`` code path (changed
  path routing, lockfile/generated skipping, chunking, Stage 2 verification,
  Stage 3 dedupe/sort/same-anchor merge/P2 cap). Model calls are replaced by
  deterministic fixture-provided Stage 1 and Stage 2 responses, so the run
  needs no network and no reviewer CLI.
* ``live-cli`` creates the same temporary local Git repository per fixture and
  invokes the configured real reviewer CLI through ``pr_watch_review.review()``.
  It is an on-demand maintainer check and makes real model calls.

Evaluation scope:

* ``offline-pipeline`` reports ``evaluation_scope = pipeline_conformance``.
  It validates routing, chunking, Stage 2 verification handling, Stage 3
  dedupe/sort/same-anchor merge/P2 cap and fixture consistency; it does not
  measure live LLM semantic detection quality because its model responses are
  fixture-provided.
* ``live-cli`` reports ``evaluation_scope = model_live`` and measures the
  configured real reviewer CLI on the same synthetic fixtures.

Metrics are defined as follows:

* Blocking precision = matched expected P0/P1 anchors / predicted P0/P1 anchors.
* Blocking recall = matched expected P0/P1 anchors / expected P0/P1 anchors.
* FPR = negative fixtures with at least one predicted P0/P1 finding / negative fixtures.
* P2 noise = mean published P2 findings per fixture, the number of fixtures
  whose published P2 count exceeds the fixture's ``max_p2`` (0..2), and the
  exact post-Stage-2/post-merge P2 candidate count and dropped-by-cap count
  recorded immediately before and after ``cap_p2_findings``.
* Lens routing accuracy = fixtures whose real routed lens tuple equals the
  fixture expectation / fixtures.
* Category accuracy = matched expected findings whose predicted category equals
  the expected category / all expected published findings that declare a
  category.
"""
import argparse
import copy
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))

import pr_watch_review as review_module  # noqa: E402

DEFAULT_FIXTURES = HERE / "review_eval_fixtures"
SEVERITIES = ("P0", "P1", "P2")
SEVERITY_RANK = {"P0": 0, "P1": 1, "P2": 2}
LENSES = tuple(review_module.SCAN_LENSES)
CATEGORIES = tuple(review_module.FINDING_CATEGORIES)
MANUAL_CATEGORIES = tuple(review_module.MANUAL_REPAIR_CATEGORIES)
REPAIR_MODES = ("auto", "manual", "none")
FIXTURE_KEYS = frozenset({
    "id", "title", "kind", "pr", "changed_paths", "skipped_paths", "base_files",
    "head_files", "diff", "changed_lines", "stage1", "stage2", "expectation",
})
EXPECTATION_KEYS = frozenset({
    "lenses", "blocking", "severity", "category", "repair_mode", "max_p2",
    "published", "p2_count", "p2_capped", "p2_candidates_before_cap",
})
SCOPE = {
    "offline-pipeline": (
        "pipeline_conformance",
        "offline-pipeline validates routing, chunking, Stage 2/3 transforms, gates and fixture "
        "consistency with fixture-provided responses; it does not measure live LLM semantic "
        "detection quality. Use --mode live-cli for real model evaluation.",
    ),
    "live-cli": (
        "model_live",
        "live-cli invokes the configured real reviewer CLI through pr_watch_review.review() "
        "and measures live model quality on the synthetic fixtures.",
    ),
}


class EvalError(Exception):
    """A fixture, CLI or pipeline error that prevents a trustworthy evaluation."""


def _require(condition, message):
    if not condition:
        raise EvalError(message)


def _valid_path(path):
    if not isinstance(path, str) or not path or path.startswith("/") or "\\" in path:
        return False
    if any(ord(ch) < 0x20 for ch in path):
        return False
    return all(segment not in ("", ".", "..") for segment in path.split("/"))


def _nonempty_string(value):
    return isinstance(value, str) and bool(value.strip())


def _parse_diff_files(diff):
    """Parse a unified diff strictly and return (file entries, added line sets)."""
    _require(isinstance(diff, str) and diff.strip(), "fixture diff must be a non-empty unified diff")
    files = []
    current = None
    hunk = None
    in_hunk = False
    for raw in diff.splitlines(True):
        line = raw[:-1] if raw.endswith("\n") else raw
        if line.startswith("diff --git "):
            parts = line[len("diff --git "):].split()
            _require(len(parts) == 2 and parts[0].startswith("a/") and parts[1].startswith("b/"),
                     "malformed diff --git header in fixture diff: %r" % line)
            old_git, new_git = parts[0][2:], parts[1][2:]
            _require(_valid_path(old_git) and _valid_path(new_git),
                     "unsafe path in diff --git header: %r" % line)
            current = {"git_old": old_git, "git_new": new_git, "old_path": None,
                       "new_path": None, "hunks": []}
            files.append(current)
            hunk = None
            in_hunk = False
            continue
        _require(current is not None, "diff content before diff --git header: %r" % line)
        if line.startswith("@@"):
            _require(current["old_path"] is not None or current["new_path"] is not None,
                     "hunk before file headers in fixture diff")
            match = re.match(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@", line)
            _require(match is not None, "malformed hunk header in fixture diff: %r" % line)
            old_count = int(match.group(2)) if match.group(2) is not None else 1
            new_count = int(match.group(4)) if match.group(4) is not None else 1
            hunk = {"old_start": int(match.group(1)), "old_count": old_count,
                    "new_start": int(match.group(3)), "new_count": new_count, "lines": []}
            current["hunks"].append(hunk)
            in_hunk = True
            continue
        if in_hunk:
            if line.startswith("\\"):
                continue
            _require(line.startswith(("+", "-", " ")),
                     "unexpected diff line inside hunk: %r" % line)
            hunk["lines"].append(raw)
            continue
        if line.startswith("--- "):
            target = line[4:].strip()
            if target == "/dev/null":
                current["old_path"] = None
            else:
                _require(target.startswith("a/"), "unexpected --- path in fixture diff: %r" % target)
                path = target[2:]
                _require(_valid_path(path), "unsafe path in fixture diff: %r" % path)
                _require(path == current["git_old"],
                         "--- path %r does not match diff --git a path %r" % (path, current["git_old"]))
                current["old_path"] = path
            continue
        if line.startswith("+++ "):
            target = line[4:].strip()
            if target == "/dev/null":
                current["new_path"] = None
            else:
                _require(target.startswith("b/"), "unexpected +++ path in fixture diff: %r" % target)
                path = target[2:]
                _require(_valid_path(path), "unsafe path in fixture diff: %r" % path)
                _require(path == current["git_new"],
                         "+++ path %r does not match diff --git b path %r" % (path, current["git_new"]))
                current["new_path"] = path
            continue
        # Non-hunk metadata such as "new file mode" or "deleted file mode" is allowed.
    _require(files, "fixture diff has no diff --git headers")
    added = {}
    for entry in files:
        old_path, new_path = entry["old_path"], entry["new_path"]
        _require(old_path is not None or new_path is not None,
                 "diff file entry has neither --- nor +++ path")
        _require(entry["hunks"], "diff file entry has no hunks")
        if old_path is not None and new_path is not None:
            _require(old_path == new_path,
                     "rename diffs are not supported in fixtures: %r -> %r" % (old_path, new_path))
        path = new_path if new_path is not None else old_path
        _require(path in (entry["git_old"], entry["git_new"]),
                 "diff path %r does not match diff --git header" % path)
        added.setdefault(path, set())
        for hunk in entry["hunks"]:
            old_seen = new_seen = 0
            new_line = hunk["new_start"]
            for raw in hunk["lines"]:
                line = raw[:-1] if raw.endswith("\n") else raw
                if line.startswith("+"):
                    added[path].add(new_line)
                    new_line += 1
                    new_seen += 1
                elif line.startswith("-"):
                    old_seen += 1
                elif line.startswith(" "):
                    new_line += 1
                    old_seen += 1
                    new_seen += 1
            _require(old_seen == hunk["old_count"],
                     "hunk old line count mismatch in fixture diff for %s" % path)
            _require(new_seen == hunk["new_count"],
                     "hunk new line count mismatch in fixture diff for %s" % path)
    return files, added


def parse_unified_diff(diff):
    """Validate a unified diff and return {head path: set(added new-file lines)}."""
    return _parse_diff_files(diff)[1]


def verify_diff_against_files(base_files, head_files, diff):
    """Apply the fixture diff to base_files and require it to reproduce head_files."""
    files, _ = _parse_diff_files(diff)
    for entry in files:
        old_path, new_path = entry["old_path"], entry["new_path"]
        old_text = base_files.get(old_path, "") if old_path is not None else ""
        old_lines = old_text.splitlines(True)
        output = []
        position = 0
        for hunk in entry["hunks"]:
            start = hunk["old_start"] if hunk["old_count"] == 0 else hunk["old_start"] - 1
            _require(0 <= start <= len(old_lines) and start >= position,
                     "hunk start out of range in fixture diff for %s" % old_path)
            output.extend(old_lines[position:start])
            position = start
            for raw in hunk["lines"]:
                line = raw[:-1] if raw.endswith("\n") else raw
                if line.startswith("\\"):
                    continue
                content = raw[1:]
                if line.startswith("+"):
                    output.append(content)
                elif line.startswith("-"):
                    _require(position < len(old_lines) and old_lines[position] == content,
                             "fixture diff removal does not match base_files for %s" % old_path)
                    position += 1
                elif line.startswith(" "):
                    _require(position < len(old_lines) and old_lines[position] == content,
                             "fixture diff context does not match base_files for %s" % old_path)
                    output.append(content)
                    position += 1
        output.extend(old_lines[position:])
        result = "".join(output)
        path = new_path if new_path is not None else old_path
        if new_path is None:
            _require(path not in head_files or head_files.get(path, "") == "",
                     "deleted path still exists in head_files: %s" % path)
            expected = ""
        else:
            expected = head_files.get(new_path, "")
        _require(result == expected,
                 "fixture diff does not reproduce head_files for %s" % path)


def _validate_expected_finding(finding, changed_paths, changed_lines, label):
    _require(isinstance(finding, dict), "%s must be an object" % label)
    allowed = {"path", "line", "severity", "category", "summary_contains", "suggestion_contains"}
    required = {"path", "line", "severity", "category"}
    _require(required <= set(finding) <= allowed, "%s has invalid keys" % label)
    path = finding["path"]
    _require(path in changed_paths, "%s path is not a changed path: %r" % (label, path))
    line = finding["line"]
    _require(isinstance(line, int) and not isinstance(line, bool) and line >= 1,
             "%s line must be a positive integer" % label)
    _require(line in changed_lines[path], "%s line %s is not a changed line in %s" % (label, line, path))
    _require(finding["severity"] in SEVERITIES, "%s has an invalid severity" % label)
    _require(finding["category"] in CATEGORIES, "%s has an invalid category" % label)
    for key in ("summary_contains", "suggestion_contains"):
        if key in finding:
            value = finding[key]
            _require(isinstance(value, list) and value and all(_nonempty_string(item) for item in value),
                     "%s %s must be a non-empty list of strings" % (label, key))


def _validate_stage1_finding(finding, changed_paths, changed_lines, label):
    _require(isinstance(finding, dict), "%s must be an object" % label)
    allowed = {"path", "line", "severity", "category", "summary", "suggestion", "root_cause"}
    required = {"path", "line", "severity", "category", "summary", "suggestion"}
    _require(required <= set(finding) <= allowed, "%s has invalid keys" % label)
    path = finding["path"]
    _require(path in changed_paths, "%s path is not a changed path: %r" % (label, path))
    line = finding["line"]
    _require(isinstance(line, int) and not isinstance(line, bool) and line >= 1,
             "%s line must be a positive integer" % label)
    _require(line in changed_lines[path], "%s line %s is not a changed line in %s" % (label, line, path))
    _require(finding["severity"] in SEVERITIES, "%s has an invalid severity" % label)
    _require(finding["category"] in CATEGORIES, "%s has an invalid category" % label)
    _require(_nonempty_string(finding["summary"]), "%s summary must be non-empty" % label)
    _require(_nonempty_string(finding["suggestion"]), "%s suggestion must be non-empty" % label)
    if "root_cause" in finding:
        _require(_nonempty_string(finding["root_cause"]), "%s root_cause must be non-empty" % label)


def _validate_stage2_record(record, label):
    _require(isinstance(record, dict), "%s must be an object" % label)
    allowed = {"verdict", "category", "reason", "summary", "suggestion"}
    required = {"verdict", "category", "reason"}
    _require(required <= set(record) <= allowed, "%s has invalid keys" % label)
    _require(record["verdict"] in ("confirm", "downgrade", "drop"), "%s has an invalid verdict" % label)
    _require(record["category"] in CATEGORIES, "%s has an invalid category" % label)
    _require(_nonempty_string(record["reason"]), "%s reason must be non-empty" % label)
    for key in ("summary", "suggestion"):
        if key in record:
            _require(_nonempty_string(record[key]), "%s %s must be non-empty" % (label, key))


def validate_fixture(data, source="fixture"):
    """Validate one fixture object strictly; raise EvalError on any schema gap."""
    _require(isinstance(data, dict), "%s must be a JSON object" % source)
    _require(set(data) == FIXTURE_KEYS,
             "%s keys must be exactly %s" % (source, ", ".join(sorted(FIXTURE_KEYS))))
    fixture_id = data["id"]
    _require(isinstance(fixture_id, str) and re.fullmatch(r"[a-z0-9][a-z0-9-]*", fixture_id) is not None,
             "%s id must be kebab-case" % source)
    _require(_nonempty_string(data["title"]), "%s title must be non-empty" % source)
    _require(data["kind"] in ("positive", "negative"), "%s kind must be positive or negative" % source)
    pr = data["pr"]
    _require(isinstance(pr, dict) and set(pr) == {"title", "body"}
             and _nonempty_string(pr["title"]) and isinstance(pr["body"], str),
             "%s pr must have title and body" % source)
    changed_paths = data["changed_paths"]
    _require(isinstance(changed_paths, list) and changed_paths
             and all(_valid_path(path) for path in changed_paths)
             and len(set(changed_paths)) == len(changed_paths),
             "%s changed_paths must be unique safe paths" % source)
    changed_set = set(changed_paths)
    skipped = data["skipped_paths"]
    _require(isinstance(skipped, list) and all(_valid_path(path) for path in skipped)
             and len(set(skipped)) == len(skipped) and set(skipped) <= changed_set,
             "%s skipped_paths must be a unique subset of changed_paths" % source)
    expected_skipped = {path for path in changed_paths if review_module.is_skipped_review_path(path)}
    _require(set(skipped) == expected_skipped,
             "%s skipped_paths %s do not match skipped review paths %s" % (
                 source, sorted(skipped), sorted(expected_skipped)))
    base_files, head_files = data["base_files"], data["head_files"]
    for name, files in (("base_files", base_files), ("head_files", head_files)):
        _require(isinstance(files, dict) and all(_valid_path(path) and isinstance(text, str)
                                                 for path, text in files.items()),
                 "%s %s must map safe paths to text" % (source, name))
    _require(set(base_files) | set(head_files) == changed_set,
             "%s base_files/head_files must cover changed_paths" % source)
    for path in changed_paths:
        _require(base_files.get(path) != head_files.get(path),
                 "%s changed path %s has identical base and head content" % (source, path))
    changed_lines = data["changed_lines"]
    _require(isinstance(changed_lines, dict) and set(changed_lines) == changed_set,
             "%s changed_lines must cover changed_paths" % source)
    for path, lines in changed_lines.items():
        _require(isinstance(lines, list) and lines
                 and all(isinstance(line, int) and not isinstance(line, bool) and line >= 1 for line in lines)
                 and lines == sorted(set(lines)),
                 "%s changed_lines for %s must be sorted positive integers" % (source, path))
    added = parse_unified_diff(data["diff"])
    verify_diff_against_files(base_files, head_files, data["diff"])
    _require(set(added) == changed_set,
             "%s diff paths %s do not match changed_paths %s" % (source, sorted(added), sorted(changed_set)))
    for path in changed_paths:
        _require(added[path] == set(changed_lines[path]),
                 "%s diff added lines for %s do not match changed_lines" % (source, path))
    stage1 = data["stage1"]
    _require(isinstance(stage1, dict) and set(stage1) <= set(LENSES),
             "%s stage1 must map scan lenses to findings" % source)
    for lens, findings in stage1.items():
        _require(isinstance(findings, list), "%s stage1[%s] must be a list" % (source, lens))
        for index, finding in enumerate(findings):
            _validate_stage1_finding(finding, changed_set, changed_lines,
                                     "%s stage1[%s][%d]" % (source, lens, index))
    stage2 = data["stage2"]
    _require(isinstance(stage2, list), "%s stage2 must be a list" % source)
    for index, record in enumerate(stage2):
        _validate_stage2_record(record, "%s stage2[%d]" % (source, index))
    expectation = data["expectation"]
    _require(isinstance(expectation, dict) and set(expectation) == EXPECTATION_KEYS,
             "%s expectation has invalid keys" % source)
    lenses = expectation["lenses"]
    _require(isinstance(lenses, list) and all(lens in LENSES for lens in lenses)
             and len(set(lenses)) == len(lenses)
             and lenses == [lens for lens in LENSES if lens in set(lenses)],
             "%s expectation lenses must be a canonical unique lens list" % source)
    _require(set(stage1) <= set(lenses),
             "%s stage1 lenses %s must be a subset of expectation lenses %s" % (
                 source, sorted(stage1), sorted(lenses)))
    candidate_count = 0
    for findings in stage1.values():
        seen = set()
        unique = []
        for finding in findings:
            key = review_module.finding_dedupe_key(finding)
            if key in seen:
                continue
            seen.add(key)
            unique.append(finding)
        candidate_count += sum(1 for finding in unique if finding["severity"] in ("P0", "P1"))
    _require(len(stage2) == candidate_count,
             "%s stage2 has %d records but stage1 has %d P0/P1 candidates" % (
                 source, len(stage2), candidate_count))
    _require(isinstance(expectation["blocking"], bool), "%s expectation blocking must be bool" % source)
    _require(expectation["severity"] in SEVERITIES or expectation["severity"] is None,
             "%s expectation severity is invalid" % source)
    _require(expectation["category"] in CATEGORIES or expectation["category"] is None,
             "%s expectation category is invalid" % source)
    _require(expectation["repair_mode"] in REPAIR_MODES, "%s expectation repair_mode is invalid" % source)
    max_p2 = expectation["max_p2"]
    _require(isinstance(max_p2, int) and not isinstance(max_p2, bool) and 0 <= max_p2 <= 2,
             "%s expectation max_p2 must be 0..2" % source)
    published = expectation["published"]
    _require(isinstance(published, list), "%s expectation published must be a list" % source)
    for index, finding in enumerate(published):
        _validate_expected_finding(finding, changed_set, changed_lines,
                                   "%s expectation published[%d]" % (source, index))
    expected_order = sorted(published, key=lambda item: (
        SEVERITY_RANK[item["severity"]], item["path"], item["line"]))
    _require(published == expected_order,
             "%s expectation published must be sorted P0 -> P1 -> P2 by path and line" % source)
    p2_count = expectation["p2_count"]
    _require(isinstance(p2_count, int) and not isinstance(p2_count, bool)
             and 0 <= p2_count <= max_p2,
             "%s expectation p2_count must be within max_p2" % source)
    _require(isinstance(expectation["p2_capped"], bool), "%s expectation p2_capped must be bool" % source)
    p2_before = expectation["p2_candidates_before_cap"]
    _require(isinstance(p2_before, int) and not isinstance(p2_before, bool) and p2_before >= 0,
             "%s expectation p2_candidates_before_cap must be a non-negative integer" % source)
    _require(p2_count <= p2_before,
             "%s expectation p2_count cannot exceed p2_candidates_before_cap" % source)
    if not published:
        _require(expectation["severity"] is None and expectation["category"] is None
                 and not expectation["blocking"] and expectation["repair_mode"] == "none"
                 and p2_count == 0 and not expectation["p2_capped"],
                 "%s empty expectation must be clean and non-blocking" % source)
    else:
        highest_rank = min(SEVERITY_RANK[item["severity"]] for item in published)
        highest = [item for item in published if SEVERITY_RANK[item["severity"]] == highest_rank]
        _require(expectation["severity"] == highest[0]["severity"]
                 and expectation["category"] == highest[0]["category"],
                 "%s expectation severity/category must match its highest published finding" % source)
        blocking_expected = any(item["severity"] in ("P0", "P1") for item in published)
        _require(expectation["blocking"] == blocking_expected,
                 "%s expectation blocking must match its published severities" % source)
        manual = any(item["severity"] == "P1" and item["category"] in MANUAL_CATEGORIES
                     for item in published)
        if expectation["blocking"]:
            _require(expectation["repair_mode"] == ("manual" if manual else "auto"),
                     "%s expectation repair_mode must match its published findings" % source)
        else:
            _require(expectation["repair_mode"] == "none",
                     "%s non-blocking expectation repair_mode must be none" % source)
    return data


def load_fixtures(directory=None):
    directory = Path(directory) if directory is not None else DEFAULT_FIXTURES
    _require(directory.is_dir(), "fixtures directory not found: %s" % directory)
    files = sorted(directory.glob("*.json"))
    _require(files, "no fixture JSON files in %s" % directory)
    fixtures = []
    seen = set()
    for path in files:
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError) as error:
            raise EvalError("cannot read fixture %s: %s" % (path.name, error))
        validate_fixture(data, path.name)
        _require(data["id"] not in seen, "duplicate fixture id: %s" % data["id"])
        seen.add(data["id"])
        fixtures.append(data)
    return fixtures


def _git_env(root):
    env = dict(os.environ)
    for key in list(env):
        if key.startswith("GIT_"):
            env.pop(key)
    home = root / "home"
    home.mkdir(parents=True, exist_ok=True)
    env.update({
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": os.devnull,
        "HOME": str(home),
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_AUTHOR_NAME": "Review Eval",
        "GIT_AUTHOR_EMAIL": "review-eval@example.invalid",
        "GIT_COMMITTER_NAME": "Review Eval",
        "GIT_COMMITTER_EMAIL": "review-eval@example.invalid",
    })
    return env


def _git(args, cwd, env):
    result = subprocess.run(["git"] + list(args), cwd=str(cwd), env=env,
                            capture_output=True, text=True, timeout=120)
    if result.returncode:
        detail = (result.stderr or result.stdout).strip()[-800:]
        raise EvalError("git %s failed: %s" % (" ".join(args), detail))
    return result.stdout


def _write_files(repo, files):
    for path, text in files.items():
        target = repo / path
        target.parent.mkdir(parents=True, exist_ok=True)
        with open(str(target), "w", encoding="utf-8", newline="\n") as handle:
            handle.write(text)


def _make_repo(fixture, root):
    repo = root / "repo"
    repo.mkdir()
    env = _git_env(root)
    _write_files(repo, fixture["base_files"])
    _git(["init", "-q"], repo, env)
    _git(["add", "-A"], repo, env)
    _git(["commit", "-q", "--allow-empty", "-m", "base"], repo, env)
    base = _git(["rev-parse", "HEAD"], repo, env).strip()
    for path in fixture["base_files"]:
        if path not in fixture["head_files"]:
            target = repo / path
            if target.exists():
                target.unlink()
    _write_files(repo, fixture["head_files"])
    _git(["add", "-A"], repo, env)
    _git(["commit", "-q", "-m", "head"], repo, env)
    head = _git(["rev-parse", "HEAD"], repo, env).strip()
    return repo, base, head


def _pr_record(fixture, base, head):
    pr = dict(fixture["pr"])
    pr.update({"number": 1, "headRefOid": head, "baseRefOid": base,
               "url": "https://example.invalid/pr/1"})
    return pr


def _envelope(findings):
    return json.dumps({
        "subtype": "success",
        "is_error": False,
        "permission_denials": [],
        "result": "",
        "structured_output": {"findings": findings},
    })


def _repo_metadata(repo, base, head):
    changed = review_module.changed_paths(str(repo), base, head)
    review_paths = [path for path in changed if not review_module.is_skipped_review_path(path)]
    skipped = [path for path in changed if review_module.is_skipped_review_path(path)]
    return {
        "changed_paths": list(changed),
        "skipped_paths": skipped,
        "actual_lenses": list(review_module.select_scan_lenses(review_paths)),
    }


def _review_capturing_cap(pr, repo, config, fake_run=None):
    """Run review() and record exact P2 counts immediately around cap_p2_findings."""
    cap = {"called": False, "p2_before": 0, "p2_after": 0, "dropped": 0}
    original_cap = review_module.cap_p2_findings
    original_run = review_module.run

    def recording_cap(findings, limit=review_module.MAX_P2_FINDINGS):
        result = original_cap(findings, limit)
        p2_before = sum(1 for finding in findings if finding["severity"] == "P2")
        p2_after = sum(1 for finding in result if finding["severity"] == "P2")
        cap.update({
            "called": True,
            "p2_before": p2_before,
            "p2_after": p2_after,
            "dropped": p2_before - p2_after,
        })
        return result

    review_module.cap_p2_findings = recording_cap
    if fake_run is not None:
        review_module.run = fake_run
    try:
        findings = review_module.review("example/repository", pr, str(repo), config)
    finally:
        review_module.cap_p2_findings = original_cap
        if fake_run is not None:
            review_module.run = original_run
    return findings, cap


def _run_offline(fixture, repo, base, head):
    pr = _pr_record(fixture, base, head)
    stage2 = copy.deepcopy(fixture["stage2"])
    used = {"stage2": 0}
    calls = []

    def fake_run(argv, cwd=None, timeout=120, environ=None, input_text=None, **kwargs):
        prompt = input_text or ""
        if "adversarial verifier" in prompt or "Verify the candidate finding" in prompt:
            if used["stage2"] >= len(stage2):
                raise EvalError("fixture %s exhausted stage2 responses" % fixture["id"])
            record = stage2[used["stage2"]]
            used["stage2"] += 1
            calls.append({"kind": "verifier", "argv": list(argv), "prompt": prompt})
            return subprocess.CompletedProcess(list(argv), 0, _envelope([record]), "")
        match = re.search(r"under the (\w+) specialist scan lens", prompt)
        if match is None:
            raise EvalError("cannot determine scan lens from Stage 1 prompt for %s" % fixture["id"])
        lens = match.group(1)
        findings = copy.deepcopy(fixture["stage1"].get(lens, []))
        calls.append({"kind": "stage1", "lens": lens, "argv": list(argv), "prompt": prompt})
        return subprocess.CompletedProcess(list(argv), 0, _envelope(findings), "")

    try:
        findings, cap = _review_capturing_cap(
            pr, repo, {"timeout_seconds": 120}, fake_run=fake_run)
    except review_module.WatchError as error:
        raise EvalError("offline pipeline failed for %s: %s" % (fixture["id"], error))
    if used["stage2"] != len(stage2):
        raise EvalError("fixture %s did not consume every stage2 response (%d of %d)" % (
            fixture["id"], used["stage2"], len(stage2)))
    called_lenses = tuple(lens for lens in LENSES
                          if lens in {call["lens"] for call in calls if call["kind"] == "stage1"})
    meta = _repo_metadata(repo, base, head)
    meta.update({
        "calls": calls,
        "called_lenses": list(called_lenses),
        "verifier_calls": sum(1 for call in calls if call["kind"] == "verifier"),
        "p2_candidates_before_cap": cap["p2_before"],
        "p2_dropped_by_cap": cap["dropped"],
        "p2_after_cap": cap["p2_after"],
        "cap_called": cap["called"],
    })
    return findings, meta


def _run_live(fixture, repo, base, head, reviewer_command, reviewer_model, timeout_seconds):
    pr = _pr_record(fixture, base, head)
    config = {"command": reviewer_command, "timeout_seconds": int(timeout_seconds)}
    if reviewer_model:
        config["model"] = reviewer_model
    try:
        findings, cap = _review_capturing_cap(pr, repo, config)
    except (review_module.WatchError, OSError) as error:
        raise EvalError("live-cli review failed for %s: %s" % (fixture["id"], error))
    meta = _repo_metadata(repo, base, head)
    meta.update({
        "calls": [],
        "called_lenses": None,
        "verifier_calls": None,
        "p2_candidates_before_cap": cap["p2_before"],
        "p2_dropped_by_cap": cap["dropped"],
        "p2_after_cap": cap["p2_after"],
        "cap_called": cap["called"],
    })
    return findings, meta


def _finding_key(finding):
    return (finding["path"], finding["line"], finding["severity"])


def _match_findings(expected, actual):
    used = set()
    pairs = []
    unmatched_expected = []
    for item in expected:
        found = None
        for index, candidate in enumerate(actual):
            if index in used:
                continue
            if _finding_key(item) == _finding_key(candidate):
                found = index
                break
        if found is None:
            unmatched_expected.append(item)
        else:
            used.add(found)
            pairs.append((item, actual[found]))
    unmatched_actual = [candidate for index, candidate in enumerate(actual) if index not in used]
    return pairs, unmatched_expected, unmatched_actual


def _strict_mismatches(fixture, actual, meta):
    reasons = []
    expectation = fixture["expectation"]
    if sorted(meta["changed_paths"]) != sorted(fixture["changed_paths"]):
        reasons.append("changed paths %s != expected %s" % (
            sorted(meta["changed_paths"]), sorted(fixture["changed_paths"])))
    if sorted(meta["skipped_paths"]) != sorted(fixture["skipped_paths"]):
        reasons.append("skipped paths %s != expected %s" % (
            sorted(meta["skipped_paths"]), sorted(fixture["skipped_paths"])))
    if list(meta["actual_lenses"]) != list(expectation["lenses"]):
        reasons.append("routed lenses %s != expected %s" % (
            list(meta["actual_lenses"]), list(expectation["lenses"])))
    if meta.get("called_lenses") is not None and list(meta["called_lenses"]) != list(expectation["lenses"]):
        reasons.append("Stage 1 called lenses %s != expected %s" % (
            list(meta["called_lenses"]), list(expectation["lenses"])))
    if meta.get("verifier_calls") is not None and meta["verifier_calls"] != len(fixture["stage2"]):
        reasons.append("verifier calls %d != stage2 responses %d" % (
            meta["verifier_calls"], len(fixture["stage2"])))
    pairs, missing, extra = _match_findings(expectation["published"], actual)
    if missing:
        reasons.append("missing expected findings: %s" % ", ".join(
            "%s:%s %s" % (item["path"], item["line"], item["severity"]) for item in missing))
    if extra:
        reasons.append("unexpected findings: %s" % ", ".join(
            "%s:%s %s" % (item["path"], item["line"], item["severity"]) for item in extra))
    for expected, found in pairs:
        if expected["category"] != found["category"]:
            reasons.append("%s:%s category %s != expected %s" % (
                found["path"], found["line"], found["category"], expected["category"]))
        for token in expected.get("summary_contains", []):
            if token not in found["summary"]:
                reasons.append("%s:%s summary missing %r" % (found["path"], found["line"], token))
        for token in expected.get("suggestion_contains", []):
            if token not in found["suggestion"]:
                reasons.append("%s:%s suggestion missing %r" % (found["path"], found["line"], token))
    actual_p2 = sum(1 for finding in actual if finding["severity"] == "P2")
    if actual_p2 != expectation["p2_count"]:
        reasons.append("published P2 count %d != expected %d" % (actual_p2, expectation["p2_count"]))
    if meta["p2_candidates_before_cap"] != expectation["p2_candidates_before_cap"]:
        reasons.append("P2 candidates before cap %d != expected %d" % (
            meta["p2_candidates_before_cap"], expectation["p2_candidates_before_cap"]))
    if meta["p2_dropped_by_cap"] != meta["p2_candidates_before_cap"] - actual_p2:
        reasons.append("P2 dropped by cap %d != candidates %d - published %d" % (
            meta["p2_dropped_by_cap"], meta["p2_candidates_before_cap"], actual_p2))
    capped = meta["p2_dropped_by_cap"] > 0
    if capped != expectation["p2_capped"]:
        reasons.append("P2 capped=%s != expected %s" % (capped, expectation["p2_capped"]))
    return reasons


def _run_fixture(fixture, mode, options):
    with tempfile.TemporaryDirectory(prefix="review-eval-") as directory:
        root = Path(directory)
        repo, base, head = _make_repo(fixture, root)
        if mode == "offline-pipeline":
            actual, meta = _run_offline(fixture, repo, base, head)
        else:
            actual, meta = _run_live(fixture, repo, base, head,
                                     options["reviewer_command"], options["reviewer_model"],
                                     options["timeout_seconds"])
    reasons = _strict_mismatches(fixture, actual, meta) if mode == "offline-pipeline" else []
    return {
        "id": fixture["id"],
        "kind": fixture["kind"],
        "actual": actual,
        "expected": fixture["expectation"]["published"],
        "meta": meta,
        "mismatches": reasons,
    }


def compute_metrics(fixtures, runs):
    true_positive = false_positive = false_negative = 0
    lens_correct = 0
    category_correct = 0
    category_total = 0
    p2_counts = []
    p2_over_limit = 0
    p2_capped_fixtures = 0
    p2_candidates_total = 0
    p2_dropped_total = 0
    negative_total = 0
    negative_blocking = 0
    for fixture, run in zip(fixtures, runs):
        expectation = fixture["expectation"]
        actual = run["actual"]
        expected_blocking = [item for item in expectation["published"]
                             if item["severity"] in ("P0", "P1")]
        actual_blocking = [item for item in actual if item["severity"] in ("P0", "P1")]
        pairs, missing, extra = _match_findings(expected_blocking, actual_blocking)
        true_positive += len(pairs)
        false_negative += len(missing)
        false_positive += len(extra)
        if list(run["meta"]["actual_lenses"]) == list(expectation["lenses"]):
            lens_correct += 1
        all_pairs, _, _ = _match_findings(expectation["published"], actual)
        for item in expectation["published"]:
            if item["category"] is not None:
                category_total += 1
        for expected, found in all_pairs:
            if expected["category"] is not None and expected["category"] == found["category"]:
                category_correct += 1
        p2_count = sum(1 for item in actual if item["severity"] == "P2")
        p2_counts.append(p2_count)
        if p2_count > expectation["max_p2"]:
            p2_over_limit += 1
        p2_candidates_total += run["meta"]["p2_candidates_before_cap"]
        p2_dropped_total += run["meta"]["p2_dropped_by_cap"]
        if run["meta"]["p2_dropped_by_cap"] > 0:
            p2_capped_fixtures += 1
        if fixture["kind"] == "negative":
            negative_total += 1
            if actual_blocking:
                negative_blocking += 1
    count = len(runs)
    precision = (true_positive / float(true_positive + false_positive)
                 if true_positive + false_positive else 1.0)
    recall = (true_positive / float(true_positive + false_negative)
              if true_positive + false_negative else 1.0)
    fpr = negative_blocking / float(negative_total) if negative_total else 0.0
    return {
        "blocking_precision": precision,
        "blocking_recall": recall,
        "fpr": fpr,
        "p2_mean": (sum(p2_counts) / float(count)) if count else 0.0,
        "p2_over_limit_count": p2_over_limit,
        "p2_capped_fixtures": p2_capped_fixtures,
        "p2_candidates_before_cap_total": p2_candidates_total,
        "p2_dropped_by_cap_total": p2_dropped_total,
        "lens_routing_accuracy": lens_correct / float(count) if count else 0.0,
        "category_accuracy": (category_correct / float(category_total)) if category_total else 1.0,
        "blocking_tp": true_positive,
        "blocking_fp": false_positive,
        "blocking_fn": false_negative,
        "negative_blocking_fixtures": negative_blocking,
        "negative_fixtures": negative_total,
        "lens_correct": lens_correct,
        "lens_total": count,
        "category_correct": category_correct,
        "category_total": category_total,
    }


def select_fixtures(fixtures, filter_values):
    if not filter_values:
        return fixtures
    tokens = []
    for value in filter_values:
        tokens.extend(part.strip().lower() for part in value.split(",") if part.strip())
    if not tokens:
        return fixtures
    selected = [fixture for fixture in fixtures
                if any(token in fixture["id"].lower() for token in tokens)]
    if not selected:
        raise EvalError("no fixtures match filter: %s" % ", ".join(tokens))
    return selected


def run_evaluation(fixtures, mode, options):
    runs = [_run_fixture(fixture, mode, options) for fixture in fixtures]
    metrics = compute_metrics(fixtures, runs)
    mismatches = []
    if mode == "offline-pipeline":
        for run in runs:
            if run["mismatches"]:
                mismatches.append({"id": run["id"], "reasons": run["mismatches"]})
    return runs, metrics, mismatches


def threshold_failures(metrics, minimum_precision, minimum_recall, maximum_fpr):
    failures = []
    if minimum_precision is not None and metrics["blocking_precision"] < minimum_precision:
        failures.append("blocking precision %.6f < required %.6f" % (
            metrics["blocking_precision"], minimum_precision))
    if minimum_recall is not None and metrics["blocking_recall"] < minimum_recall:
        failures.append("blocking recall %.6f < required %.6f" % (
            metrics["blocking_recall"], minimum_recall))
    if maximum_fpr is not None and metrics["fpr"] > maximum_fpr:
        failures.append("FPR %.6f > allowed %.6f" % (metrics["fpr"], maximum_fpr))
    return failures


def build_parser():
    parser = argparse.ArgumentParser(
        description="Run the maintainer-local offline semantic review evaluation.")
    parser.add_argument("--mode", choices=("offline-pipeline", "live-cli"),
                        default="offline-pipeline",
                        help="offline-pipeline uses fixture-provided responses and no network; "
                             "live-cli calls the configured reviewer CLI (default: offline-pipeline)")
    parser.add_argument("--fixtures", default=str(DEFAULT_FIXTURES),
                        help="fixture directory (default: scripts/operations/review_eval_fixtures)")
    parser.add_argument("--filter", action="append", default=[],
                        help="comma-separated fixture id substrings to run; repeatable")
    parser.add_argument("--json", action="store_true", dest="json_output",
                        help="print the complete report as JSON")
    parser.add_argument("--min-precision", type=float, default=None,
                        help="fail when blocking precision is below this 0..1 threshold")
    parser.add_argument("--min-recall", type=float, default=None,
                        help="fail when blocking recall is below this 0..1 threshold")
    parser.add_argument("--max-fpr", type=float, default=None,
                        help="fail when the negative-fixture FPR is above this 0..1 threshold")
    parser.add_argument("--reviewer-command", default="claude",
                        help="reviewer executable or argv prefix for live-cli")
    parser.add_argument("--reviewer-model", default=None,
                        help="optional reviewer model for live-cli")
    parser.add_argument("--timeout-seconds", type=int, default=600,
                        help="total review timeout for live-cli (30..7200)")
    return parser


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    for name, value in (("--min-precision", args.min_precision),
                        ("--min-recall", args.min_recall),
                        ("--max-fpr", args.max_fpr)):
        if value is not None and not 0.0 <= value <= 1.0:
            parser.error("%s must be between 0 and 1" % name)
    if args.mode == "live-cli" and not 30 <= args.timeout_seconds <= 7200:
        parser.error("--timeout-seconds must be between 30 and 7200")
    try:
        fixtures = select_fixtures(load_fixtures(args.fixtures), args.filter)
        options = {
            "reviewer_command": args.reviewer_command,
            "reviewer_model": args.reviewer_model,
            "timeout_seconds": args.timeout_seconds,
        }
        runs, metrics, mismatches = run_evaluation(fixtures, args.mode, options)
    except EvalError as error:
        print("review_eval: %s" % error, file=sys.stderr)
        return 2
    failures = threshold_failures(metrics, args.min_precision, args.min_recall, args.max_fpr)
    if args.mode == "offline-pipeline" and mismatches:
        failures.append("%d fixture expectation mismatch(es)" % len(mismatches))
    evaluation_scope, scope_note = SCOPE[args.mode]
    report = {
        "mode": args.mode,
        "evaluation_scope": evaluation_scope,
        "scope_note": scope_note,
        "fixture_count": len(fixtures),
        "positive_count": sum(1 for fixture in fixtures if fixture["kind"] == "positive"),
        "negative_count": sum(1 for fixture in fixtures if fixture["kind"] == "negative"),
        "metrics": metrics,
        "thresholds": {
            "min_precision": args.min_precision,
            "min_recall": args.min_recall,
            "max_fpr": args.max_fpr,
        },
        "mismatches": mismatches,
        "failures": failures,
        "results": [
            {
                "id": run["id"],
                "kind": run["kind"],
                "lenses": run["meta"]["actual_lenses"],
                "actual": run["actual"],
                "expected": run["expected"],
                "p2_candidates_before_cap": run["meta"]["p2_candidates_before_cap"],
                "p2_dropped_by_cap": run["meta"]["p2_dropped_by_cap"],
                "mismatches": run["mismatches"],
            }
            for run in runs
        ],
    }
    if args.json_output:
        print(json.dumps(report, indent=2, sort_keys=True))
    else:
        print("mode=%s evaluation_scope=%s fixtures=%d positive=%d negative=%d" % (
            args.mode, evaluation_scope, report["fixture_count"],
            report["positive_count"], report["negative_count"]))
        print("scope_note=%s" % scope_note)
        print("blocking_precision=%.6f blocking_recall=%.6f fpr=%.6f" % (
            metrics["blocking_precision"], metrics["blocking_recall"], metrics["fpr"]))
        print("p2_mean=%.6f p2_over_limit_count=%d p2_capped_fixtures=%d" % (
            metrics["p2_mean"], metrics["p2_over_limit_count"], metrics["p2_capped_fixtures"]))
        print("p2_candidates_before_cap_total=%d p2_dropped_by_cap_total=%d" % (
            metrics["p2_candidates_before_cap_total"], metrics["p2_dropped_by_cap_total"]))
        print("lens_routing_accuracy=%.6f category_accuracy=%.6f" % (
            metrics["lens_routing_accuracy"], metrics["category_accuracy"]))
        for mismatch in mismatches:
            print("MISMATCH %s: %s" % (mismatch["id"], "; ".join(mismatch["reasons"])))
        for failure in failures:
            print("FAIL %s" % failure)
        print("result=%s" % ("FAIL" if failures else "PASS"))
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
