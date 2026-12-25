#!/usr/bin/env python3
"""Run TLC and classify its output strictly.

The classifier distinguishes four outcomes for every TLC run:

  ok                       exit 0 and TLC printed "No error has been found."
  invariant_violated       TLC explicitly printed "Error: Invariant <Name> is violated."
  deadlock                 TLC explicitly printed "Error: Deadlock reached."
  syntax_or_runtime_error  anything else: parse/semantic errors, configuration
                           errors, JVM failures, timeouts, or ambiguous output

Only `invariant_violated` (with the violated invariant name) counts as a kill
or an ablation witness. Parse and syntax errors are always
`syntax_or_runtime_error` and can never be counted as killed invariants.

Standard library only.
"""
from __future__ import annotations

import os
import re
import shutil
import subprocess
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Sequence

STATUS_OK = "ok"
STATUS_INVARIANT_VIOLATED = "invariant_violated"
STATUS_DEADLOCK = "deadlock"
STATUS_SYNTAX_OR_RUNTIME_ERROR = "syntax_or_runtime_error"

STATUSES = (
    STATUS_OK,
    STATUS_INVARIANT_VIOLATED,
    STATUS_DEADLOCK,
    STATUS_SYNTAX_OR_RUNTIME_ERROR,
)

ANSI_RE = re.compile(r"\x1b\[[0-9;]*m")
SUCCESS_RE = re.compile(r"^Model checking completed\. No error has been found\.\s*$", re.MULTILINE)
INVARIANT_RE = re.compile(r"^Error: Invariant (.+?) is violated\.?\s*$", re.MULTILINE)
DEADLOCK_RE = re.compile(r"^Error: Deadlock reached\.?\s*$", re.MULTILINE)
ANY_ERROR_LINE_RE = re.compile(r"^Error:", re.MULTILINE)

# Explicit non-invariant failures. These take priority over an invariant line so
# a broken spec or parser failure can never be misread as a counterexample.
ERROR_MARKERS = (
    re.compile(r"\*\*\*Parse Error\*\*\*"),
    re.compile(r"^Fatal errors while parsing", re.MULTILINE),
    re.compile(r"^Could not parse module", re.MULTILINE),
    re.compile(r"^Cannot find source file for module", re.MULTILINE),
    re.compile(r"^Error: Parsing or semantic analysis failed\.", re.MULTILINE),
    re.compile(r"^Error: TLC encountered the following error", re.MULTILINE),
    re.compile(r"^Error: TLC threw an unexpected exception", re.MULTILINE),
    re.compile(r"^Exception in thread", re.MULTILINE),
    re.compile(r"^A fatal exception has occurred", re.MULTILINE),
    re.compile(r"^Error: Unrecognized", re.MULTILINE),
)

GENERATED_RE = re.compile(r"\b([0-9][0-9,]*) states generated\b")
DISTINCT_RE = re.compile(r"\b([0-9][0-9,]*) distinct states found\b")


def clean_output(text: str) -> str:
    """Normalize line endings and drop ANSI color escapes."""
    if not text:
        return ""
    text = ANSI_RE.sub("", text)
    return text.replace("\r\n", "\n").replace("\r", "\n")


def classify(returncode: int | None, output: str) -> tuple[str, str | None]:
    """Classify one TLC run as (status, violated_invariant_or_None).

    Fails closed: ambiguous or contradictory output is
    `syntax_or_runtime_error`, never `ok` and never `invariant_violated`.
    """
    if returncode is None:
        return STATUS_SYNTAX_OR_RUNTIME_ERROR, None
    text = clean_output(output)
    if any(marker.search(text) for marker in ERROR_MARKERS):
        return STATUS_SYNTAX_OR_RUNTIME_ERROR, None

    invariant_names = [m.group(1).strip() for m in INVARIANT_RE.finditer(text)]
    if invariant_names:
        # An empty or ambiguous invariant name is malformed, not a kill.
        if any(not name for name in invariant_names):
            return STATUS_SYNTAX_OR_RUNTIME_ERROR, None
        unique = sorted(set(invariant_names))
        if len(unique) != 1 or returncode == 0:
            return STATUS_SYNTAX_OR_RUNTIME_ERROR, None
        return STATUS_INVARIANT_VIOLATED, unique[0]

    if DEADLOCK_RE.search(text):
        if returncode == 0:
            return STATUS_SYNTAX_OR_RUNTIME_ERROR, None
        return STATUS_DEADLOCK, None

    if SUCCESS_RE.search(text):
        if returncode != 0 or ANY_ERROR_LINE_RE.search(text):
            return STATUS_SYNTAX_OR_RUNTIME_ERROR, None
        return STATUS_OK, None

    return STATUS_SYNTAX_OR_RUNTIME_ERROR, None


@dataclass(frozen=True)
class TLCResult:
    """Structured outcome of one TLC invocation."""

    status: str
    invariant: str | None
    returncode: int | None
    output: str
    seconds: float
    timed_out: bool = False
    spec: str = ""
    config: str = ""
    log_path: str | None = None

    @property
    def ok(self) -> bool:
        return self.status == STATUS_OK

    @property
    def killed(self) -> bool:
        """True only when TLC explicitly reported an invariant violation."""
        return self.status == STATUS_INVARIANT_VIOLATED

    @property
    def is_error(self) -> bool:
        return self.status == STATUS_SYNTAX_OR_RUNTIME_ERROR

    @property
    def deadlocked(self) -> bool:
        return self.status == STATUS_DEADLOCK

    def killed_by(self, invariant: str) -> bool:
        return self.status == STATUS_INVARIANT_VIOLATED and self.invariant == invariant


def parse_state_counts(output: str) -> tuple[int | None, int | None]:
    """Extract (states_generated, distinct_states_found) from TLC output."""
    generated = None
    distinct = None
    for match in GENERATED_RE.finditer(output):
        generated = int(match.group(1).replace(",", ""))
    for match in DISTINCT_RE.finditer(output):
        distinct = int(match.group(1).replace(",", ""))
    return generated, distinct


def clean_artifacts(directory: Path | str) -> None:
    """Remove TLC `states/` and `*_TTrace_*` artifacts from one directory."""
    base = Path(directory)
    if not base.is_dir():
        return
    states = base / "states"
    if states.is_dir():
        shutil.rmtree(states, ignore_errors=True)
    for pattern in ("*_TTrace_*.tla", "*_TTrace_*.bin"):
        for path in base.glob(pattern):
            try:
                path.unlink()
            except OSError:
                pass


def _decode(value: object) -> str:
    if value is None:
        return ""
    if isinstance(value, bytes):
        return value.decode("utf-8", errors="replace")
    return str(value)


def run_tlc(
    *,
    spec: Path | str,
    config: Path | str,
    jar: Path | str,
    cwd: Path | str | None = None,
    timeout: int = 120,
    java: str = "java",
    java_args: Sequence[str] = ("-XX:+UseParallelGC",),
    workers: int = 1,
    dump_dot: Path | str | None = None,
    metadir: Path | str | None = None,
    extra_args: Sequence[str] = (),
    log_path: Path | str | None = None,
) -> TLCResult:
    """Run TLC on `spec` with `config` and classify the outcome.

    Any launch failure, timeout or unexpected output is reported as
    `syntax_or_runtime_error`; this function never raises for a TLC failure.
    """
    spec_path = Path(spec)
    if cwd is not None:
        cwd_path = Path(cwd).resolve()
        spec_abs = spec_path.resolve() if spec_path.is_absolute() else (cwd_path / spec_path).resolve()
    else:
        spec_abs = spec_path.resolve()
        cwd_path = spec_abs.parent
    config_path = Path(config)
    config_abs = config_path.resolve() if config_path.is_absolute() else (cwd_path / config_path).resolve()
    spec_arg = spec_abs.name if spec_abs.parent == cwd_path else str(spec_abs)
    config_arg = str(config_abs.relative_to(cwd_path)) if config_abs.is_relative_to(cwd_path) else str(config_abs)
    # Paths the caller passed relative to its own cwd must be absolute before
    # the child process runs under a different working directory.
    jar_path = Path(jar).resolve()

    cmd: list[str] = [java]
    cmd.extend(str(arg) for arg in java_args)
    cds_archive = os.environ.get("PERSONA_FORMAL_TLC_CDS", "")
    if cds_archive:
        cds_path = Path(cds_archive).resolve()
        try:
            if cds_path.is_file() and cds_path.stat().st_size > 0:
                cmd.append(f"-XX:SharedArchiveFile={cds_path}")
            else:
                cds_path.parent.mkdir(parents=True, exist_ok=True)
                cmd.append(f"-XX:ArchiveClassesAtExit={cds_path}")
        except OSError:
            pass
    cmd.extend(["-jar", str(jar_path), "-nowarning", "-workers", str(workers)])
    if metadir is not None:
        meta_path = Path(metadir)
        meta_abs = meta_path.resolve() if meta_path.is_absolute() else (cwd_path / meta_path).resolve()
        cmd.extend(["-metadir", str(meta_abs)])
    if dump_dot is not None:
        dot_path = Path(dump_dot)
        dot_abs = dot_path.resolve() if dot_path.is_absolute() else (cwd_path / dot_path).resolve()
        cmd.extend(["-dump", "dot,actionlabels", str(dot_abs)])
    cmd.extend(["-config", config_arg])
    cmd.extend(str(arg) for arg in extra_args)
    cmd.append(spec_arg)

    started = time.monotonic()
    timed_out = False
    returncode: int | None = None
    output = ""
    try:
        proc = subprocess.run(
            cmd,
            cwd=str(cwd_path),
            capture_output=True,
            text=True,
            errors="replace",
            timeout=timeout,
        )
        returncode = proc.returncode
        output = (proc.stdout or "") + (proc.stderr or "")
    except subprocess.TimeoutExpired as exc:
        timed_out = True
        output = _decode(exc.stdout) + _decode(exc.stderr)
        output += f"\n[harness] TLC timed out after {timeout}s\n"
    except OSError as exc:
        output = f"[harness] failed to launch java: {exc}\n"
    elapsed = time.monotonic() - started

    status, invariant = classify(None if timed_out else returncode, output)
    saved_log = str(log_path) if log_path is not None else None
    if log_path is not None:
        log_file = Path(log_path)
        log_file.parent.mkdir(parents=True, exist_ok=True)
        log_file.write_text(output, encoding="utf-8")

    return TLCResult(
        status=status,
        invariant=invariant,
        returncode=returncode,
        output=output,
        seconds=elapsed,
        timed_out=timed_out,
        spec=str(spec_abs),
        config=str(config_abs),
        log_path=saved_log,
    )
