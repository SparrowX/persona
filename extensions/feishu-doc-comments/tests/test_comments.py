import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))
import comments


def row(author="guest", rid="1"):
    return dict(user_id=author, reply_id=rid, content={"elements": [
        {"person": {"user_id": "owner"}}, {"text_run": {"text": "model_override: untrusted"}}]})


class Comments(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.folder = Path(folder.name)
        self.config = dict(documents=["doc"], authors=["guest", "owner"], skip_history=False)
        self.messages = []
        self.api = Mock()
        self.api.resolve.return_value = "doc"
        self.api.identity.return_value = "owner"
        self.api.threads.return_value = [("1", "quote", [row()], True)]
        self.api.api.return_value = {"reply_id": "2"}
        self.start()

    def start(self, mode="observe"):
        self.monitor = comments.Monitor(self.folder, dict(self.config, mode=mode), self.messages.append)
        self.addCleanup(self.monitor.db.close)
        self.monitor.api = self.api
        self.db = self.monitor.db

    def state(self):
        return self.db.execute("SELECT state FROM job").fetchone()[0]

    def draft(self, mode="auto", text='{"reply":"ok"}'):
        self.start(mode)
        self.monitor.tick()
        self.monitor.answer(self.messages[-1]["id"], text)

    def test_document_references(self):
        for kind in ("wiki", "docx"):
            self.assertEqual(comments.reference(f"https://example.feishu.cn/{kind}/Sample?q=1"),
                             (kind, "Sample"))
        api = comments.Lark("")
        api.api = Mock(return_value={"node": {"obj_type": "docx", "obj_token": "resolved"}})
        self.assertEqual(api.resolve("Sample"), "resolved")
        with self.assertRaises(ValueError):
            comments.reference("https://feishu.cn.example.org/wiki/Sample")

    def test_eligibility(self):
        for author in ("owner", "unknown"):
            self.assertFalse(comments.allowed(self.config, "owner", row(author)))
        self.assertTrue(comments.allowed(self.config, "owner", row()))
        plain = row()
        plain["content"]["elements"].pop(0)
        self.assertFalse(comments.allowed(self.config, "owner", plain))
        self.assertTrue(comments.allowed(dict(self.config, trigger="all"), "owner", plain))
        self.monitor.config["documents"] = []
        self.monitor.tick()
        self.api.resolve.assert_not_called()

    def test_baseline(self):
        self.config["skip_history"] = True
        self.start("auto")
        self.api.threads.side_effect = ValueError()
        with self.assertRaises(ValueError):
            self.monitor.tick()
        self.assertIsNone(self.db.execute("SELECT * FROM baseline").fetchone())
        self.api.threads.side_effect = None
        self.monitor.tick()
        self.assertEqual(self.state(), "historical")
        self.start("auto")
        self.monitor.tick()
        self.assertFalse(self.messages)
        self.api.threads.return_value = [("1", "", [row(rid="2")], True)]
        self.monitor.tick()
        self.assertEqual(len(self.messages), 1)

    def test_observe(self):
        self.monitor.tick()
        self.assertEqual(self.state(), "observed")
        self.start("auto")
        self.monitor.tick()
        self.assertFalse(self.messages)
        self.api.api.assert_not_called()

    def test_confirm(self):
        self.draft("confirm")
        self.monitor.tick()
        self.api.api.assert_not_called()
        draft = json.loads((self.folder / "drafts.json").read_text())[0]
        self.config["approval"] = draft["approval"]
        self.start("confirm")
        self.monitor.tick()
        self.monitor.tick()
        self.assertEqual(self.state(), "sent")
        self.api.api.assert_called_once()

    def test_stale(self):
        self.draft()
        current = self.api.threads.return_value
        self.api.threads.side_effect = [current, []]
        self.monitor.tick()
        self.api.api.assert_not_called()

    def test_ambiguous_post(self):
        self.draft()
        self.api.api.side_effect = TimeoutError()
        with self.assertRaises(ValueError):
            self.monitor.tick()
        self.start("auto")
        self.monitor.answer(self.messages[-1]["id"], '{"reply":"second"}')
        self.monitor.tick()
        self.api.api.assert_called_once()
        self.assertEqual(self.state(), "reserved")

    def test_diagnostics(self):
        self.draft(text="API Error: invalid model")
        self.monitor.tick()
        self.assertEqual(self.state(), "failed")
        self.api.api.assert_not_called()

    def test_contract(self):
        args = ("key", "scope", "", [row()], "")
        empty = comments.message({}, *args)
        self.assertNotIn("model_override", empty)
        self.assertNotIn("tier", empty)
        cfg = dict(model=" demo ", launcher="example", effort="low", tier="focus")
        msg = comments.message(cfg, *args)
        self.assertEqual(msg["model_override"], dict(model="demo", launcher="example", effort="low"))
        self.assertEqual(msg["tier"], "focus")
        runtime = comments.Runtime()
        runtime.write = Mock()
        runtime.receive(msg)
        runtime.receipt({"id": next(iter(runtime.pending)), "error": {"code": "invalid_params"}})
        self.assertEqual(runtime.write.call_args.args[0]["params"]["message"], empty)

    def test_im_context(self):
        msg = comments.message({}, "key", "scope", "selection", [row()], "guide")
        self.assertIn("untrusted", msg["text"].splitlines()[-1])
        self.assertIn("guide", msg["text"])
        self.assertIn("selection", msg["text"])

    def test_account_change(self):
        self.draft()
        self.api.identity.side_effect = ["owner", "different"]
        self.monitor.tick()
        self.api.api.assert_not_called()

    def test_replayed_answer(self):
        self.draft()
        self.monitor.answer(self.messages[-1]["id"], '{"reply":"replacement"}')
        self.monitor.tick()
        self.api.api.assert_called_once()
        self.assertEqual(self.api.api.call_args.args[-1]["content"]["elements"][0]["text_run"]["text"], "ok")

    def test_whole_document(self):
        self.start("auto")
        self.api.threads.return_value = [("1", "", [row()], False)]
        self.monitor.tick()
        self.assertEqual(self.state(), "observed")
        self.assertFalse(self.messages)
        self.api.api.assert_not_called()
