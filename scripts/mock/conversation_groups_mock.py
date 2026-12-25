"""Conversation tags and groups (#9719, #25940; docs/assistant/assistant.md "Conversation tags" and "Conversation
groups"): everyday chats that carry `tags`, and `conversation_groups` / `conversation_tag_filters` on GET
/api/v1/assistant, for the lists that draw them. Made-up chats only.

MOCK_CONVERSATION_GROUPS=1 three groups (one empty) and a manager that takes group writes; =none the same chats with no
group yet; =old a hub from before groups: only its tag filters, which clients draw without editing.
"""
import os

MODE = os.environ.get("MOCK_CONVERSATION_GROUPS", "")
HELP = ("MOCK_CONVERSATION_GROUPS=1|none|old  everyday Persona chats with tags, in three groups (=1), in none yet "
        "(=none), or on a hub from before groups that has only tag filters (=old) (#25987)")
GROUPS = [{"tag": "旅行", "color": "blue"}, {"tag": "装修", "color": "amber"}, {"tag": "读书会", "color": "teal"}]
# (id, title, state, minutes ago, last words, tags)
CHATS = [
    ("trip", "京都五天行程", "idle", 14, "第三天改成岚山和嵯峨野，早上去人少。", ["旅行"]),
    ("visa", "签证材料清单", "unread", 38, "还差一张在职证明，模板放在最后了。", ["旅行", "家庭"]),
    ("hotel", "酒店比价", "working", 6, "正在比较四条附近的三家……", ["旅行"]),
    ("kitchen", "厨房橱柜报价对比", "needs_you", 52, "要不要把台面换成岩板？", ["装修"]),
    ("pipes", "水电改造要问的事", "idle", 60 * 20, "一共 9 个问题，按房间排好了。", ["装修"]),
    ("receipt", "报销单还差一张发票", "needs_you", 25, "打车的那张要重新开吗？", ["工作"]),
    ("dinner", "帮我约周五和韩梅梅吃饭", "idle", 31, "已经在日历里加好了。", ["家庭"]),
    ("checkup", "体检报告怎么看", "unread", 75, "三项偏高，都不急，下次复查时留意。", ["健康"]),
    ("notes", "整理这个季度的读书笔记", "idle", 60 * 3, "第 30 本整理好了。", []),
    ("gift", "给爸妈选生日礼物", "idle", 60 * 5, "按预算挑了三样。", ["家庭"]),
    ("weekly", "周报草稿", "idle", 60 * 9, "写好了，先给你看一版。", ["工作"]),
    ("fitness", "每周健身计划", "idle", 60 * 26, "这周跑步三次，力量两次。", ["健康"]),
    ("garden", "阳台种什么好养", "idle", 60 * 30, "朝北的话先试薄荷和绿萝。", []),
    ("english", "英语口语练习", "idle", 60 * 52, "今天练的是点餐。", []),
]


def register(d):
    d.help(HELP)
    if not MODE:
        return
    hub = d.hub
    main = hub.ASSISTANT_CONFIG["main"]
    kept = [s for s in hub.ASSISTANT if s["session_id"] == main]
    rows = []
    for name, title, state, minutes, last, tags in CHATS:
        s = hub.assistant_sess("groups-" + name, title, minutes, last)
        s.update(origin="user", state=state, status=hub.STATUS_OF_STATE[state],
                 pending_interactions=1 if state == "needs_you" else 0)
        if state in ("unread", "working"):
            s["seen_at"] = None
        if tags:
            s["tags"] = list(tags)
        rows.append(s)
    hub.ASSISTANT[:] = kept + rows
    before = hub.assistant_state

    def assistant_state(space="", archived=False):
        out = before(space, archived)
        if space:
            return out
        out["pinned_conversations"] = [{"conversation_id": "groups-fitness", "machine_id": "server"}]
        out["conversation_pins_supported"] = True
        out["conversation_tag_filters"] = ["旅行", "装修"] if MODE == "old" else None
        if MODE != "old":
            out["conversation_groups"] = [] if MODE == "none" else [dict(g) for g in GROUPS]
            out["conversation_groups_conditional"] = True
        return out

    hub.assistant_state = assistant_state
