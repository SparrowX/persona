"""The mock hub's replies that show HTML pages (#41216, reply_pages_mock.py): each page stands behind its reply as the hub
sends it, and the route answers every one of them, the two that can't be read included."""
import importlib
import os
import re
import sys
import unittest
from urllib.parse import quote

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import reply_pages_mock as m  # noqa: E402


class Hub:
    def __init__(self):
        self.ITEMS, self.SESSIONS, self.seq = {}, [], 0

    def it(self, role, kind, ts_min, text=""):
        self.seq += 1
        return {"id": f"item-{self.seq}#0", "seq": self.seq, "ts": str(ts_min), "role": role, "kind": kind, "text": text}

    def sess(self, machine, session_id, title, *rest):
        return {"machine_id": machine, "session_id": session_id, "title": title}


class Registry:
    def __init__(self):
        self.hub, self.helps, self.routes = Hub(), [], []

    def help(self, line):
        self.helps.append(line)

    def route(self, method, pattern, handler):
        self.routes.append((method, re.compile(pattern), handler))


class Handler:
    def __init__(self):
        self.status, self.headers, self.body = 0, {}, b""
        self.wfile = self

    def send_response(self, status):
        self.status = status

    def send_header(self, name, value):
        self.headers[name] = value

    def end_headers(self):
        pass

    def write(self, body):
        self.body = body

    def send_json(self, body, status=200):
        self.status, self.body = status, body


def registered(mode):
    d = Registry()
    os.environ["MOCK_REPLY_PAGES"] = mode
    try:
        importlib.reload(m).register(d)
    finally:
        os.environ.pop("MOCK_REPLY_PAGES", None)
    return d


class ReplyPagesMockTest(unittest.TestCase):
    def test_off_leaves_the_hub_alone(self):
        d = registered("")
        self.assertEqual((d.hub.SESSIONS, d.hub.ITEMS, d.routes, len(d.helps)), ([], {}, [], 1))

    def test_each_page_follows_its_reply_and_is_answered(self):
        d = registered("1")
        items = d.hub.ITEMS[m.SESSION]
        self.assertEqual([s["session_id"] for s in d.hub.SESSIONS], [m.SESSION])
        self.assertEqual(len({i["id"] for i in items}), len(items))
        (method, pattern, handler), = d.routes
        self.assertEqual(method, "GET")
        statuses = []
        for before, item in zip(items, items[1:]):
            if item["kind"] != "visualization":
                continue
            self.assertEqual((item["seq"], item["role"], item["id"].split("#")[0]), (before["seq"], "assistant", before["id"].split("#")[0]))
            self.assertNotIn("text", item)
            self.assertTrue(item["visualization"]["path"].endswith(".html"))
            path = "/api/v1/sessions/macbook/%s/items/%s/visualization" % (m.SESSION, quote(item["id"], safe=""))
            h = Handler()
            handler(h, type("Req", (), {"match": pattern.fullmatch(path)}))
            statuses.append(h.status)
            if h.status == 200:
                self.assertIn(b"var(--p-surface", h.body)
                self.assertEqual(h.headers["Content-Length"], str(len(h.body)))
            else:
                self.assertIn("error", h.body)
        self.assertEqual(statuses, [200, 404, 409, 200])
        other = type("Req", (), {"match": pattern.fullmatch("/api/v1/sessions/macbook/%s/items/none/visualization" % m.SESSION)})
        self.assertIs(handler(Handler(), other), False)


if __name__ == "__main__":
    unittest.main()
