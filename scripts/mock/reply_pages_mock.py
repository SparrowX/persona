"""Replies that show HTML pages (`visualization` items, docs/integrations/codex.md "Visualize"; #41216).

MOCK_REPLY_PAGES=1: an Agents chat on the MacBook ("Latency review") whose answers show pages: a table and chart taller
than a card may be; two in one reply, one whose file is gone and one whose computer cannot be reached; and a small
interactive one last. GET …/items/{id}/visualization serves them as the hub does, in the app's own colors (`--p-*`).
Made-up content.
"""
import os
from urllib.parse import unquote

MODE = os.environ.get("MOCK_REPLY_PAGES", "")
HELP = ("MOCK_REPLY_PAGES=1  an Agents chat whose answers show HTML pages: a tall one, one that is gone, one whose computer "
        "is away and a small interactive one (#41216)")

SESSION = "a1f3c2d4-0000-4000-8000-000000041216"
FOLDER = "/Users/me/.codex/visualizations/2026/12/24/" + SESSION

STYLE = """<style>
body{margin:0;padding:4px 16px 16px;font:14px/1.45 var(--p-font-sans,sans-serif);color:var(--p-ink,#171717);background:var(--p-surface,#fff)}
h1{font-size:17px;margin:0 0 2px} p{margin:0 0 12px;color:var(--p-ink-2,#666)}
.tiles{display:grid;grid-template-columns:repeat(3,1fr);gap:8px;margin-bottom:14px}
.tile{padding:8px 10px;border-radius:var(--p-radius-control,8px);background:var(--p-inset,#f3f3f3)}
.tile b{display:block;font-size:17px} .over{color:var(--p-red,#b3261e)}
.bar{display:grid;grid-template-columns:104px 1fr 40px;gap:8px;align-items:center;margin:6px 0}
.bar i{display:block;height:12px;border-radius:0 4px 4px 0;background:var(--p-accent,#2f6feb)} .bar span:last-child{text-align:right}
button{font:inherit;padding:8px 14px;border:0;border-radius:var(--p-radius-control,8px);background:var(--p-ink,#171717);color:var(--p-surface,#fff)}
table{width:100%;border-collapse:collapse;margin-top:12px} td,th{padding:6px 0;text-align:left;border-top:1px solid var(--p-border-strong,#ddd)}
</style>"""

REGIONS = [("Europe", 412), ("Asia Pacific", 268), ("South America", 208), ("North America", 131)]


def bars(rows):
    return "".join('<div class="bar"><span>%s</span><span><i style="width:%d%%"></i></span><span%s>%d</span></div>'
                   % (name, ms * 100 // 412, ' class="over"' if ms > 300 else "", ms) for name, ms in rows)


def latency():
    """A page of a card's height with a button that adds its numbers as a table."""
    rows = "".join("<tr><td>%s</td><td>%d ms</td></tr>" % row for row in REGIONS)
    return (STYLE + "<h1>Latency by region</h1><p>p95 in milliseconds, last 7 days. The target is 300 ms.</p>"
            '<div class="tiles"><div class="tile">Slowest<b class="over">412 ms</b></div><div class="tile">Median<b>238 ms</b></div>'
            '<div class="tile">Over target<b>1 of 4</b></div></div>' + bars(REGIONS) +
            '<p></p><button id="more">Show the numbers</button><table id="numbers" hidden>' + rows + "</table>"
            "<script>document.getElementById('more').onclick=function(){var t=document.getElementById('numbers');t.hidden=!t.hidden}</script>")


def requests():
    """A page much taller than a card: a table of 40 rows."""
    rows = "".join("<tr><td>%02d:00</td><td>%s</td><td>%d ms</td></tr>" % (n % 24, REGIONS[n % 4][0], 120 + n * 37 % 300) for n in range(40))
    return STYLE + "<h1>Slowest requests</h1><p>One an hour, the newest first.</p><table><tr><th>Hour</th><th>Region</th><th>p95</th></tr>" + rows + "</table>"


# item id -> the page, or the refusal the hub answers with (status, body).
PAGES = {}


def reply(hub, minutes, text, *pages):
    """A reply and its pages after it, with the same seq: (title, file, page or refusal) each."""
    said = hub.it("assistant", "text", minutes, text=text)
    out = [said]
    for n, (title, name, page) in enumerate(pages, 1):
        item = {**said, "id": said["id"].replace("#0", "#%d" % n), "kind": "visualization",
                "visualization": {"path": FOLDER + "/" + name, **({"title": title} if title else {})}}
        del item["text"]
        PAGES[item["id"]] = page
        out.append(item)
    return out


def page(h, req):
    """GET …/items/{id}/visualization."""
    found = PAGES.get(unquote(req.match["item"]))
    if found is None:
        return False
    if isinstance(found, tuple):
        return h.send_json(found[1], found[0])
    body = found.encode()
    h.send_response(200)
    h.send_header("Content-Type", "text/html; charset=utf-8")
    h.send_header("Content-Length", str(len(body)))
    h.end_headers()
    return h.wfile.write(body)


def register(d):
    d.help(HELP)
    if not MODE:
        return
    hub = d.hub
    gone = (404, {"error": "Not found", "code": "not_found"})
    away = (409, {"error": "Orca isn’t running on that computer. Open Orca there to see this page.", "code": "runtime_away",
                  "reason": "orca_away_page"})
    last = "Europe is: its p95 rose from 301 ms to 412 ms since Monday, over the 300 ms target. The other regions are steady."
    hub.ITEMS[SESSION] = [
        hub.it("user", "text", 12, text="List the slowest requests of the last two days"),
        *reply(hub, 11, "Here they are, one an hour. Europe is behind most of them.", ("Slowest requests", "requests.html", requests())),
        hub.it("user", "text", 8, text="Do you still have last week's charts?"),
        *reply(hub, 7, "These two are from last week.", ("Errors last week", "errors.html", gone), ("Load last week", "load.html", away)),
        hub.it("user", "text", 3, text="Which region is slow this week?"),
        *reply(hub, 2, last, ("Latency by region", "latency-by-region.html", latency())),
    ]
    hub.SESSIONS.append(hub.sess("macbook", SESSION, "Latency review", "/Users/me/code/weather", "done", "read", "weather", 1,
                                 "reply-pages", 5, 5, 2, last))
    d.route("GET", r"/api/v1/sessions/[^/]+/%s/items/(?P<item>[^/]+)/visualization" % SESSION, page)
