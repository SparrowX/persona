"""Orca bots in Agents > Bots (#41188, #41195, #41197, #41199): rows with the `bot` object, and their Home Chats.

MOCK_ORCA_BOTS=1 lists eight made-up bots among the personal Agents (and beside MOCK_PERSONAL_AGENTS' own): one that needs
you, one at work, one paused, one at rest, one that has said nothing yet, one whose computer is offline, one whose chat the
Agents list hides (its folder is on the hidden list) and one whose chat no list has. The Home Chats are ordinary sessions
of their computers; the last bot has only the conversation page, with a thought, tool calls, background work and a block
no app knows among its messages. A send to a bot is kept and answered by the next read. The list answers whole, and, with
MOCK_SESSIONS_LIST=1, by page and by count as the hub's does.

GET /mock/orca-bots?bot=<key>[&status=][&ask=][&needs=][&words=][&chat=on|off] changes one bot and sends the `agents` event;
?reset=1 puts all of them back (as /mock/reset does), ?old=1 leaves `bot` out as a hub from before it, ?old=0 brings it back.
Checked by web/e2e/agents-bots.mjs.
"""
import hashlib
import json
import os
import time
from urllib.parse import unquote

HELP = ("MOCK_ORCA_BOTS=1  eight Orca bots in Agents > Bots with their state, question, last words and Home Chat "
        "(#41197); GET /mock/orca-bots?bot=<key>&status=…&ask=… changes one")
HUB = None  # mock_hub.py's globals (mock_domains.Hub), from register

# key, title, computer, agent, label, folder, minutes since it was last active, the bot object's own words
BOTS = (
    ("release", "Release bot", "macbook", "claude", "", "~/bots/release", 2, "I drafted the 2.4 notes from the merged changes.",
     {"status": "needs_you", "needsYou": 1, "openItems": 3, "ask": "Publish the 2.4 notes today?", "purpose": "Prepares releases"}),
    ("research", "Research bot", "studio", "codex", "", "~/bots/research", 0, "Reading the three papers you sent.",
     {"status": "working", "needsYou": 0, "openItems": 2, "purpose": "Reads papers and sums them up"}),
    ("nightly", "Nightly watch", "server", "grok", "Grok", "~/bots/nightly", 300, "All green at 02:00.",
     {"status": "paused", "needsYou": 0, "openItems": 0, "purpose": "Watches the nightly build"}),
    ("docs", "Docs helper", "macbook", "claude", "", "~/bots/docs", 45, "The install page now has the Linux steps, and the old screenshots are gone.",
     {"status": "idle", "needsYou": 0, "openItems": 1, "purpose": "Keeps the handbook current"}),
    ("starter", "Starter bot", "macbook", "agy", "Antigravity", "~/bots/starter", 1500, "",
     {"status": "idle", "needsYou": 0, "openItems": 0, "purpose": "Answers questions about the build"}),
    ("travel", "Travel desk", "attic", "claude", "", "~/bots/travel", 2900, "The train at 9:40 is the cheaper one.",
     {"status": "unavailable", "needsYou": 0, "openItems": 1, "purpose": "Plans trips"}),
    ("backup", "Backup keeper", "studio", "codex", "", "~/quiet/backup", 90, "Last night's backup is complete.",
     {"status": "idle", "needsYou": 0, "openItems": 0, "purpose": "Checks the backups"}),
    ("sorter", "Inbox sorter", "server", "codex", "", "", 20, "Two of the twelve need an answer from you.",
     {"status": "idle", "needsYou": 0, "openItems": 0, "purpose": "Sorts the inbox"}),
)
NO_CHAT = "sorter"  # no list has its chat
HIDDEN_FOLDER = {"machine": "studio", "pattern": "~/quiet/*"}  # Settings > Agents' hidden folders: "Backup keeper"
STATE = {"old": False, "changed": {}, "sent": {}, "hidden": {}}
START = int(time.time())  # what the bots' last activity counts back from: a row holds still between reads


def source_of(key):
    """The bot's source and public id, as the manager derives them: never Orca's own session."""
    return "bot_orca-" + hashlib.sha256(key.encode()).hexdigest()[:12]


def chat_of(key):
    return "b0755000-0000-4000-8000-%012x" % ([b[0] for b in BOTS].index(key) + 1)


def machine_name(mid):
    return next((m["name"] for m in HUB.MACHINES if m["id"] == mid), "")


def row(entry):
    key, title, mid, agent, label, _, minutes, words, facts = entry
    changed = STATE["changed"].get(key, {})
    bot = {"machineId": mid, "machineName": machine_name(mid), "agent": agent, **({"agentLabel": label} if label else {}), **facts}
    if key != NO_CHAT:
        bot["sessionId"] = chat_of(key)
    if changed.get("chat") == "off":
        bot.pop("sessionId", None)
    elif changed.get("chat") == "on":
        bot["sessionId"] = chat_of(key)
    if "status" in changed:
        bot["status"] = changed["status"]
        bot.pop("ask", None)
        bot["needsYou"] = 1 if changed["status"] == "needs_you" else 0
    if "needs" in changed:
        bot["needsYou"] = int(changed["needs"])
    if changed.get("ask"):
        bot["ask"] = changed["ask"]
    if not bot["needsYou"]:
        bot.pop("ask", None)
    at = changed.get("at", (START - minutes * 60) * 1000)
    source = source_of(key)
    out = {"id": source + ":endpoint", "source": source, "sessionKey": "endpoint", "accountId": source[4:], "provider": "bot", "title": title,
           "kind": "bot", "canSend": bot["status"] != "unavailable", "unreadCount": 0, "rankTimeMs": at}
    said = changed.get("words", words)
    if said:
        out["previewText"] = said
    return out if STATE["old"] else {**out, "bot": bot}


def rows(hidden=False):
    bots = [r for r in map(row, BOTS) if (r["id"] in STATE["hidden"]) == hidden]
    return sorted(HUB.personal_listed(hidden) + bots, key=lambda r: (-r["rankTimeMs"], r["id"]))


def counts(found, revision):
    def tally(key):
        out = {}
        for r in found:
            value = key(r)
            out[value] = out.get(value, 0) + 1
        return out
    return {"total": len(found), "revision": revision, "machine": {}, "project": {}, "group": tally(lambda r: r.get("accountId", "")),
            "state": tally(lambda r: "unread" if r["unreadCount"] else "idle")}


def list_sessions(h, req):
    """The whole list, or by page and by count (agents.Service.ListPage): the filters the web sends, one revision at a time."""
    query = {k: v[0] for k, v in req.query.items()}
    found = rows()
    paged = os.environ.get("MOCK_SESSIONS_LIST") == "1" and query
    if not paged:
        return h.send_json({"sessions": found, "items": []})
    revision = hashlib.sha256(json.dumps(found, sort_keys=True).encode()).hexdigest()[:16]
    text = query.get("q", "").strip().lower()
    found = [r for r in found
             if (not text or any(text in str(r.get(k, "")).lower() for k in ("title", "provider", "accountId", "previewText")))
             and query.get("provider", r["provider"]) == r["provider"] and query.get("group", r.get("accountId", "")) == r.get("accountId", "")
             and query.get("source", r["source"]) == r["source"] and query.get("state", "") in ("", "unread" if r["unreadCount"] else "idle")]
    if query.get("counts") == "1":
        return h.send_json(counts(found, revision))
    if query.get("since") and query["since"] != revision:
        return h.send_json({"error": "the list changed too long ago", "code": "revision_expired"}, 409)
    start, limit = int(query.get("cursor") or 0), int(query.get("limit") or 50)
    page = [] if query.get("since") else found[start:start + limit]
    more = not query.get("since") and start + limit < len(found)
    return h.send_json({"sessions": page, "remove": [], "added": [], "total": len(found), "revision": revision, "has_more": more,
                        **({"next_cursor": str(start + limit)} if more else {}),
                        **({"counts": counts(found, revision)} if query.get("with_counts") == "1" else {})})


def list_sources(h, req):
    bots = [{"source": r["source"], "enabled": True, "providers": [{"provider": "bot", "connection": "server", "available": True}],
             "accounts": [{"accountId": r["accountId"], "provider": "bot", "displayName": r["title"], "status": "active", "sessionCount": 1}]}
            for r in map(row, BOTS)]
    return h.send_json({"sources": HUB.personal_sources() + bots})


def messages(entry):
    """A bot's conversation page: what an older hub sends of its chat, every block as it is."""
    key, _, _, _, _, _, minutes, words, facts = entry
    now = int(time.time() * 1000)

    def said(n, role, ago, *blocks):
        return {"externalId": "%s-%d" % (key, n), "sessionKey": "endpoint", "role": role, "blocks": list(blocks), "createTimeMs": now - ago * 60_000, "position": n}

    def text(x):
        return {"type": "text", "text": x}

    if key != NO_CHAT:
        out = [said(1, "user", minutes + 1, text("How far are you?")), *([said(2, "assistant", minutes, text(words))] if words else [])]
    else:
        out = [
            said(1, "user", 95, text("Anything urgent this morning?")),
            said(2, "reasoning", 95, text("**Checking** the unread mail before anything else.")),
            said(3, "assistant", 94, {"type": "tool-call", "name": "shell", "status": "completed", "input": {"command": "mail list --unread", "workdir": "~/mail"}}),
            said(4, "assistant", 94, text("Nothing urgent. The invoice can wait until Friday.")),
            said(5, "user", 25, text("Sort the twelve new ones, please.")),
            said(6, "reasoning", 25, text("Group them by sender first, then look for questions.")),
            said(7, "assistant", 24, {"type": "tool-call", "name": "shell", "status": "failed", "input": {"command": "mail tag --all todo", "env": {"DRY_RUN": "1"}}}),
            said(8, "assistant", 24, {"type": "tool-result", "text": "error: tag \"todo\" does not exist"}),
            said(9, "system", 23, {"type": "background-task", "summary": "Fetching the attachments", "status": "running"}),
            said(10, "assistant", 22, {"type": "usage_report", "totals": {"messages": 12, "answered": 10}},
                 text("Done: **ten** are filed. Two of the twelve need an answer from you:\n\n- the landlord asks about the 14th\n- the library book is due")),
        ]
    for n, (client, body, at) in enumerate(STATE["sent"].get(key, []), len(out) + 1):
        out.append(said(2 * n, "user", 0, text(body)) | {"createTimeMs": at})
        out.append(said(2 * n + 1, "assistant", 0, text("On it: " + body)) | {"createTimeMs": at + 1})
    return out


def of(req):
    """The bot a route names; None for another source's conversation."""
    source = unquote(req.match["id"]).rsplit(":", 1)[0]
    return next((b for b in BOTS if source_of(b[0]) == source), None)


def changed(key=None):
    HUB.broadcast({"type": "agents", "session_ids": [source_of(key) + ":endpoint"] if key else []})


def one(h, req):
    entry = of(req)
    return h.send_json({"session": row(entry)}) if entry else False


def read_messages(h, req):
    entry = of(req)
    if not entry:
        return False
    found, limit = messages(entry), int(req.query.get("limit", ["50"])[0])
    # the newest messages first, the earlier ones by cursor; the sorter's first turn is always on the second page
    split = 4 if entry[0] == NO_CHAT and limit > 5 else max(0, len(found) - limit)
    page = found[:split] if req.query.get("cursor") else found[split:]
    more = split > 0 and not req.query.get("cursor")
    return h.send_json({"session": row(entry), "messages": page, "hasMore": more, **({"nextCursor": "earlier"} if more else {})})


def send_message(h, req):
    entry = of(req)
    if not entry:
        return False
    body = req.json()
    sent = STATE["sent"].setdefault(entry[0], [])
    again = any(client == body.get("clientId") for client, _, _ in sent)
    if not again:
        sent.append((body.get("clientId"), body.get("text", ""), int(time.time() * 1000)))
    h.send_json({"outbox": {"clientId": body.get("clientId"), "sessionId": source_of(entry[0]) + ":endpoint", "status": "sent"}, "duplicate": again, "upstream": {"accepted": True}})
    changed(entry[0])


def note(h, req):
    """read, hide and unhide: what the page says about a conversation."""
    entry = of(req)
    if not entry:
        return False
    verb, sid = req.match["verb"], source_of(entry[0]) + ":endpoint"
    if verb == "read":
        return h.send_json({"ok": True})
    if verb == "hide":
        STATE["hidden"][sid] = int(time.time() * 1000)
    else:
        STATE["hidden"].pop(sid, None)
    h.send_json({"ok": True, "hidden": verb == "hide"})
    changed()


def control(h, req):
    query = {k: v[0] for k, v in req.query.items()}
    if "reset" in query:
        reset()
    if "old" in query:
        STATE["old"] = query["old"] != "0"
    key = query.pop("bot", None)
    if key is not None:
        if key not in [b[0] for b in BOTS]:
            return h.send_json({"error": "no such bot", "bots": [b[0] for b in BOTS]}, 404)
        STATE["changed"][key] = {**STATE["changed"].get(key, {}), **{k: v for k, v in query.items() if k in ("status", "ask", "needs", "words", "chat")},
                                 "at": int(time.time() * 1000)}
    h.send_json({"bots": [row(b) for b in BOTS], "old": STATE["old"]})
    changed(key)


def reset():
    STATE.update(old=False, changed={}, sent={}, hidden={})


def install(hub):
    """The bots' computers and Home Chats among the hub's own."""
    if not any(m["id"] == "attic" for m in hub.MACHINES):
        hub.MACHINES.append({"id": "attic", "name": "Attic PC", "kind": "ssh", "icon": "desktop", "ssh_host": "attic", "online": False, "hostname": "attic",
                             "os": "linux", "arch": "amd64", "home": "/home/me", "last_seen": hub.ago(days=2)})
    homes = {m["id"]: m.get("home", "/home/me") for m in hub.MACHINES}
    state = {"needs_you": ("blocked", "needs_you"), "working": ("working", "working"), "unavailable": ("offline", "offline")}
    for i, (key, title, mid, agent, label, folder, minutes, words, facts) in enumerate(BOTS, 1):
        if key == NO_CHAT:
            continue
        cwd = folder.replace("~", homes[mid], 1)
        status, shown = state.get(facts["status"], ("idle", "idle"))
        sid, wid = chat_of(key), "bots::" + cwd
        hub.SESSIONS.append(hub.sess(mid, sid, title, cwd, status, shown, title, 40 + i, "Home", 1, minutes, words, agent=agent, pending=facts["needsYou"],
                                     launcher=agent, model={"claude": "opus", "codex": "gpt-5.5"}.get(agent, ""), space_kind="orca", space_id=wid, workspace_id=wid, slot_id="tab-" + key, tab_id="tab-" + key,
                                     pane_id="orca:tab-%s:leaf1" % key, **({"agent_label": label} if label else {})))
        hub.ITEMS[sid] = [hub.it("user", "text", minutes + 1, text="How far are you?")] + (
            hub.tool("Bash", {"command": "make report"}, "ok", minutes) + [hub.it("assistant", "text", minutes, text=words)] if words else [])
        if facts.get("ask"):
            hub.INTERACTIONS.append({
                "id": "orcaitem_" + key, "machine_id": mid, "session_id": sid, "session_title": title, "cwd": cwd, "kind": "question", "created_at": hub.ago(minutes=minutes),
                "expires_at": hub.later(hours=24), "tool_name": "AskUserQuestion", "tool_use_id": "orcaitem_" + key,
                "questions": [{"question": facts["ask"], "header": "Release", "multi_select": False, "options": [
                    {"label": "Publish now", "description": "The notes go out with the build"}, {"label": "Wait for Monday", "description": "Nothing is sent until then"}]}]})
    hub.AGENT_DIRS_HIDDEN.setdefault(HIDDEN_FOLDER["machine"], []).append({"pattern": HIDDEN_FOLDER["pattern"], "enabled": True, "action": "hide"})


def register(d):
    global HUB
    d.help(HELP)
    if os.environ.get("MOCK_ORCA_BOTS") != "1":
        return
    HUB = d.hub
    install(d.hub)
    d.route("GET", "/api/v1/agents", list_sources)
    d.route("GET", "/api/v1/agents/sessions", list_sessions)
    d.route("GET", "/api/v1/agents/hidden", lambda h, req: h.send_json({"sessions": rows(hidden=True)}))
    d.route("GET", "/api/v1/agents/outbox", lambda h, req: h.send_json({"outbox": []}))
    d.route("GET", r"/api/v1/agents/sessions/(?P<id>[^/]+)", one)
    d.route("GET", r"/api/v1/agents/sessions/(?P<id>[^/]+)/messages", read_messages)
    d.route("POST", r"/api/v1/agents/sessions/(?P<id>[^/]+)/messages", send_message)
    d.route("POST", r"/api/v1/agents/sessions/(?P<id>[^/]+)/(?P<verb>read|hide|unhide)", note)
    d.route("GET", "/mock/orca-bots", control)
    d.on_reset(reset)
