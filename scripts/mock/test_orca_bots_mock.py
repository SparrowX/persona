#!/usr/bin/env python3
"""The bots mock (scripts/mock/orca_bots_mock.py, #41197): rows as the hub sends them with and without the `bot` object, by
page and by count, one bot changed at a time with the `agents` event, their Home Chats among the hub's sessions, the
conversation page an older hub sends, a send that is answered, and Remove from list.

    python3 -B -m unittest scripts/mock/test_orca_bots_mock.py
"""
import importlib
import json
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch
from urllib.parse import quote

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import mock_domains  # noqa: E402


class Handler:
    def __init__(self, path):
        self.path, self.sent = path, []

    def send_json(self, obj, status=200, headers=None):
        self.sent.append((status, obj))


def mount(mode="1", env=None):
    pushed = []
    other = {"id": "example:brief", "source": "example", "provider": "example", "title": "Weekly brief", "unreadCount": 2, "rankTimeMs": 1}
    namespace = {
        "MACHINES": [{"id": m, "name": n, "online": True, "home": "/home/me"} for m, n in (("server", "Server"), ("macbook", "MacBook"), ("studio", "Mac Studio"))],
        "SESSIONS": [], "ITEMS": {}, "INTERACTIONS": [], "AGENT_DIRS_HIDDEN": {},
        "sess": lambda mid, sid, title, cwd, status, state, *rest, **kw: {"machine_id": mid, "session_id": sid, "title": title, "cwd": cwd, "state": state, **kw},
        "it": lambda role, kind, minutes, **kw: {"role": role, "kind": kind, **kw},
        "tool": lambda name, given, result, minutes: [{"kind": "tool_use"}, {"kind": "tool_result"}],
        "ago": lambda **kw: "2026-01-01T00:00:00Z", "later": lambda **kw: "2026-01-02T00:00:00Z",
        "personal_listed": lambda hidden: [] if hidden else [other],
        "personal_sources": lambda: [{"source": "example", "enabled": True}],
        "broadcast": pushed.append,
    }
    registry = mock_domains.Registry(namespace)
    switches = {"MOCK_ORCA_BOTS": mode, "MOCK_SESSIONS_LIST": "", **(env or {})}
    with patch.dict(os.environ, switches):
        module = importlib.reload(importlib.import_module("orca_bots_mock"))
        module.register(mock_domains.Domain(registry, "orca_bots_mock"))

    def call(method, path, body=None):
        h = Handler(path)
        with patch.dict(os.environ, switches):
            if not registry.http(h, method, path.split("?")[0], json.dumps(body).encode() if body is not None else b""):
                return None
        return h.sent.pop()

    return registry, namespace, call, module, pushed


class OrcaBotsMockTests(unittest.TestCase):
    def bots(self, call):
        return {r["title"]: r for r in call("GET", "/api/v1/agents/sessions")[1]["sessions"]}

    def test_off_changes_nothing(self):
        registry, namespace, call, _, _ = mount("")
        self.assertIsNone(call("GET", "/api/v1/agents/sessions"))
        self.assertEqual((namespace["SESSIONS"], len(namespace["MACHINES"])), ([], 3))
        self.assertTrue(any(line.startswith("MOCK_ORCA_BOTS=") for line in registry.help_lines))

    def test_every_state_and_its_chat(self):
        _, namespace, call, module, _ = mount()
        found = self.bots(call)
        self.assertEqual({t: r["bot"]["status"] for t, r in found.items() if "bot" in r}, {
            "Release bot": "needs_you", "Research bot": "working", "Nightly watch": "paused", "Docs helper": "idle", "Starter bot": "idle",
            "Travel desk": "unavailable", "Backup keeper": "idle", "Inbox sorter": "idle"})
        self.assertNotIn("bot", found["Weekly brief"])
        asks = found["Release bot"]["bot"]
        self.assertEqual((asks["machineId"], asks["machineName"], asks["needsYou"], asks["openItems"], asks["ask"]), ("macbook", "MacBook", 1, 3, "Publish the 2.4 notes today?"))
        chats = {r["bot"].get("sessionId") for r in found.values() if "bot" in r}
        self.assertEqual(chats - {None}, {s["session_id"] for s in namespace["SESSIONS"]})
        self.assertNotIn("sessionId", found["Inbox sorter"]["bot"])
        # a bot's id is its own, never its chat's; its question is a card of that chat; one chat's folder is hidden
        self.assertTrue(all(r["id"].startswith("bot_orca-") and r["id"].endswith(":endpoint") for r in found.values() if "bot" in r))
        self.assertEqual([(ix["session_id"], ix["questions"][0]["question"]) for ix in namespace["INTERACTIONS"]], [(asks["sessionId"], asks["ask"])])
        self.assertEqual(namespace["AGENT_DIRS_HIDDEN"], {"studio": [{"pattern": "~/quiet/*", "enabled": True, "action": "hide"}]})
        self.assertEqual(len(call("GET", "/api/v1/agents")[1]["sources"]), 1 + len(module.BOTS))

    def test_pages_and_counts(self):
        _, _, call, module, _ = mount(env={"MOCK_SESSIONS_LIST": "1"})
        first = call("GET", "/api/v1/agents/sessions?summary=1&limit=5&with_counts=1")[1]
        total = len(module.BOTS) + 1
        self.assertEqual((len(first["sessions"]), first["total"], first["has_more"], first["counts"]["state"]), (5, total, True, {"idle": total - 1, "unread": 1}))
        rest = call("GET", "/api/v1/agents/sessions?summary=1&limit=5&cursor=" + first["next_cursor"])[1]
        self.assertEqual((len(rest["sessions"]), rest["has_more"], rest["revision"]), (total - 5, False, first["revision"]))
        self.assertEqual(call("GET", "/api/v1/agents/sessions?since=" + first["revision"])[1]["sessions"], [])
        self.assertEqual([r["title"] for r in call("GET", "/api/v1/agents/sessions?q=notes")[1]["sessions"]], ["Release bot"])
        call("GET", "/mock/orca-bots?bot=docs&status=working")
        self.assertEqual(call("GET", "/api/v1/agents/sessions?since=" + first["revision"])[0], 409)

    def test_one_bot_changes_with_the_event(self):
        registry, _, call, module, pushed = mount()
        self.assertEqual(call("GET", "/mock/orca-bots?bot=nobody")[0], 404)
        call("GET", "/mock/orca-bots?bot=docs&status=needs_you&ask=Which+page%3F")
        docs = self.bots(call)["Docs helper"]
        self.assertEqual((docs["bot"]["status"], docs["bot"]["needsYou"], docs["bot"]["ask"]), ("needs_you", 1, "Which page?"))
        self.assertEqual(pushed[-1], {"type": "agents", "session_ids": [docs["id"]]})
        call("GET", "/mock/orca-bots?bot=release&status=working")
        self.assertNotIn("ask", self.bots(call)["Release bot"]["bot"])
        call("GET", "/mock/orca-bots?bot=sorter&chat=on")
        self.assertEqual(self.bots(call)["Inbox sorter"]["bot"]["sessionId"], module.chat_of("sorter"))
        call("GET", "/mock/orca-bots?old=1")
        self.assertFalse(any("bot" in r for r in self.bots(call).values()))
        registry.reset()
        self.assertEqual(self.bots(call)["Docs helper"]["bot"]["status"], "idle")

    def test_the_conversation_page_and_a_send(self):
        _, _, call, module, pushed = mount()
        sid = quote(module.source_of("sorter") + ":endpoint", safe="")
        page = call("GET", "/api/v1/agents/sessions/%s/messages?limit=50" % sid)[1]
        earlier = call("GET", "/api/v1/agents/sessions/%s/messages?limit=50&cursor=%s" % (sid, page["nextCursor"]))[1]
        found = earlier["messages"] + page["messages"]
        self.assertEqual([m["position"] for m in found], list(range(1, 11)))
        self.assertEqual({b["type"] for m in found for b in m["blocks"]}, {"text", "tool-call", "tool-result", "background-task", "usage_report"})
        self.assertEqual((page["hasMore"], earlier["hasMore"], page["session"]["title"]), (True, False, "Inbox sorter"))
        sent = {"clientId": "c1", "text": "Archive the rest"}
        self.assertEqual([call("POST", "/api/v1/agents/sessions/%s/messages" % sid, sent)[1]["duplicate"] for _ in range(2)], [False, True])
        self.assertEqual(pushed[-1]["session_ids"], [module.source_of("sorter") + ":endpoint"])
        last = call("GET", "/api/v1/agents/sessions/%s/messages?limit=50" % sid)[1]["messages"][-2:]
        self.assertEqual([m["blocks"][0]["text"] for m in last], ["Archive the rest", "On it: Archive the rest"])
        # another source's conversation is not this domain's
        self.assertIsNone(call("GET", "/api/v1/agents/sessions/example%3Abrief/messages"))

    def test_remove_from_list(self):
        _, _, call, module, pushed = mount()
        sid = quote(module.source_of("docs") + ":endpoint", safe="")
        self.assertEqual(call("POST", "/api/v1/agents/sessions/%s/hide" % sid)[1], {"ok": True, "hidden": True})
        self.assertNotIn("Docs helper", self.bots(call))
        self.assertEqual([r["title"] for r in call("GET", "/api/v1/agents/hidden")[1]["sessions"]], ["Docs helper"])
        self.assertEqual(pushed[-1], {"type": "agents", "session_ids": []})
        call("POST", "/api/v1/agents/sessions/%s/unhide" % sid)
        self.assertIn("Docs helper", self.bots(call))


if __name__ == "__main__":
    unittest.main()
