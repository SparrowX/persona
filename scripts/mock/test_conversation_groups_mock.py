#!/usr/bin/env python3
"""The conversation groups mock (scripts/mock/conversation_groups_mock.py, #25987): chats with tags beside the main
conversation, and the group fields as a current hub, one with no group yet and one from before groups answer them.

    python3 scripts/mock/test_conversation_groups_mock.py
"""
import importlib
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import mock_domains  # noqa: E402


def mount(mode):
    namespace = {
        "ASSISTANT": [{"session_id": "main"}, {"session_id": "other"}],
        "ASSISTANT_CONFIG": {"main": "main"},
        "STATUS_OF_STATE": {"working": "working", "idle": "idle", "unread": "done", "needs_you": "blocked"},
        "assistant_sess": lambda sid, title, minutes, last: {"session_id": sid, "title": title, "last_text": last},
        "assistant_state": lambda space="", archived=False: {"space": space},
    }
    with patch.dict(os.environ, {"MOCK_CONVERSATION_GROUPS": mode}):
        module = importlib.reload(importlib.import_module("conversation_groups_mock"))
        module.register(mock_domains.Domain(mock_domains.Registry(namespace), "conversation_groups_mock"))
    return namespace


class ConversationGroupsMockTests(unittest.TestCase):
    def test_off_changes_nothing(self):
        hub = mount("")
        self.assertEqual([s["session_id"] for s in hub["ASSISTANT"]], ["main", "other"])
        self.assertEqual(hub["assistant_state"](), {"space": ""})

    def test_groups_and_their_chats(self):
        hub = mount("1")
        self.assertEqual(hub["ASSISTANT"][0]["session_id"], "main")
        answer = hub["assistant_state"]()
        self.assertTrue(answer["conversation_groups_conditional"])
        tags = [g["tag"] for g in answer["conversation_groups"]]
        carried = {t for s in hub["ASSISTANT"] for t in s.get("tags", [])}
        self.assertEqual([t in carried for t in tags], [True, True, False], "the last group is empty")
        self.assertTrue(any("tags" not in s for s in hub["ASSISTANT"][1:]), "a chat without tags has no field")
        self.assertEqual(hub["assistant_state"]("health"), {"space": "health"})

    def test_none_yet_and_an_older_hub(self):
        self.assertEqual(mount("none")["assistant_state"]()["conversation_groups"], [])
        old = mount("old")["assistant_state"]()
        self.assertNotIn("conversation_groups", old)
        self.assertNotIn("conversation_groups_conditional", old)
        self.assertEqual(len(old["conversation_tag_filters"]), 2)


if __name__ == "__main__":
    unittest.main()
