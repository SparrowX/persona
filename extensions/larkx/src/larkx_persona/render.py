"""Optional local delivery adapter for a claimed reply."""
import json
import os
import signal
import stat
import subprocess
import tempfile
from dataclasses import dataclass

from .command_routes import _rule_fields

# The longest fail_closed_text, in characters (one line).
FAIL_CLOSED_TEXT_MOST = 500


def _trusted(info):
    return stat.S_ISREG(info.st_mode) and not info.st_mode & 0o022 and info.st_uid in (0, os.getuid())


def _run(command, timeout, payload):
    with tempfile.TemporaryFile() as output:
        with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=output, stderr=subprocess.DEVNULL,
                              start_new_session=True, cwd="/", env={"PATH": os.defpath}) as process:
            try:
                process.communicate(json.dumps(payload).encode(), timeout=timeout)
            except subprocess.TimeoutExpired:
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                return {}
            if process.returncode or output.tell() > 65536:
                return {}
            output.seek(0)
            result = json.loads(output.read(65537).decode(), object_pairs_hook=_rule_fields)
            return result if isinstance(result, dict) else {}


def _text(value):
    if not isinstance(value, str) or "\x00" in value:
        return ""
    value.encode("utf-8")
    return value.strip()


class HookConfigChanged(Exception):
    """routes.json changed (or lost its trusted mode) after this hook was loaded from it. The reply must not fall
    back to its raw text: the caller re-reads the routes or fails the send so it can be retried."""


@dataclass(frozen=True)
class RenderHook:
    command: list
    timeout: float
    scopes: dict
    path: str
    metadata: os.stat_result
    fail_closed: bool = False
    fail_closed_text: str = ""

    @classmethod
    def parse(cls, options, path, metadata):
        if options is None:
            return None
        scopes = {"allow_group", "allow_dm", "allow_own_chat"}
        known = scopes | {"command", "timeout_seconds", "fail_closed", "fail_closed_text"}
        if not isinstance(options, dict) or options.keys() - known:
            raise ValueError("invalid outbound_hook")
        command = options.get("command")
        timeout = options.get("timeout_seconds", 5)
        if not isinstance(command, list) or not command or not all(isinstance(arg, str) and arg for arg in command):
            raise ValueError("invalid hook command")
        if type(timeout) not in (int, float) or not 0 < timeout <= 30:
            raise ValueError("invalid hook timeout")
        if any(type(options.get(key, False)) is not bool for key in scopes):
            raise ValueError("invalid hook scope")
        fail_closed = options.get("fail_closed", False)
        if type(fail_closed) is not bool:
            raise ValueError("invalid hook fail_closed")
        text = options.get("fail_closed_text")
        if text is not None and (not fail_closed or not isinstance(text, str) or not text.strip()
                                 or len(text) > FAIL_CLOSED_TEXT_MOST or len(text.splitlines()) > 1
                                 or not text.isprintable()):
            raise ValueError("invalid hook fail_closed_text")
        hook = cls(command, timeout, options, path, metadata, fail_closed, (text or "").strip())
        # A hook read from a file that is not private never runs; with fail_closed it is kept so that its replies
        # still fail closed instead of going out unrendered.
        return hook if _trusted(metadata) or fail_closed else None

    def failed(self):
        """What a reply on this hook becomes when the hook could not produce a usable answer: nothing (send the
        original reply) unless fail_closed is set, then fail_closed_text as plain text, or a terminal suppression.
        The "failed" mark is only for the caller's log."""
        closed = self.closed()
        return dict(closed, failed=True) if closed else {}

    def closed(self):
        if not self.fail_closed:
            return {}
        if self.fail_closed_text:
            return {"fallback_text": self.fail_closed_text, "plain": True}
        return {"suppress": True}

    def current(self):
        """Whether routes.json is still the trusted file this hook was read from."""
        try:
            info = os.stat(self.path)
        except OSError:
            return False
        return (_trusted(info) and os.path.samestat(info, self.metadata)
                and info.st_ctime_ns == self.metadata.st_ctime_ns)

    def deliver(self, payload):
        """Return only an unambiguous delivery instruction for this reply. Raises HookConfigChanged when routes.json
        no longer matches this hook, so a stale hook never turns into a silent raw-text fallback. Every other failure
        (an untrusted executable, a timeout, a nonzero exit, oversized, invalid or empty output) ends in failed()."""
        scope = "allow_own_chat" if payload["is_own_chat"] else "allow_" + payload["chat_kind"]
        if not self.scopes.get(scope):
            return {}
        if not self.current():
            raise HookConfigChanged()
        try:
            result = self._deliver(payload)
        except Exception:
            result = None
        return self.failed() if result is None else result

    def _deliver(self, payload):
        for index, arg in enumerate(self.command):
            if index and arg.startswith("-"):
                continue
            if not os.path.isabs(arg) or not _trusted(os.stat(arg)):
                return None
        result = _run(self.command, self.timeout, payload)
        options = {"plain": True} if result.get("plain") is True else {}
        # A native delivery that turns out to be unsendable falls back to text: with fail_closed, to the closed result.
        native = {"fail_closed": self.closed()} if self.fail_closed else {}
        if result.get("handled") is True:
            if len(result.keys() & {"post", "image_path", "message_id", "suppress"}) != 1:
                return None
            if result.get("suppress") is True:
                return {"suppress": True}
            if isinstance(result.get("post"), dict):
                return {"post": result["post"], **options, **native}
            path = result.get("image_path")
            if isinstance(path, str) and os.path.isabs(path) and os.path.realpath(path) == path:
                return {"image_path": path, **options, **native}
            ident = _text(result.get("message_id"))
            if ident and not ident.startswith("-"):
                receipt = result.get("receipt_text")
                if isinstance(receipt, str) and len(receipt.splitlines()) == 1 and receipt.isprintable():
                    return {"message_id": ident, "receipt_text": receipt.strip()}
                return {"message_id": ident}
            return None
        if result.get("handled") is False:
            # An explicit decision of the hook: its sanitized text, or the original reply when it gives none.
            return {"fallback_text": _text(result.get("fallback_text")), **options}
        return None
