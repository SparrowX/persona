// @vitest-environment jsdom
// What a bot's row says and opens (#41197): the hub's states in the words every page uses, and the bot's own chat when
// the hub names it.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { agentRoute, agentRowOpen, botLine, takeDraftAlong } from "./agent-bot";
import { personalAgentDraftKey, type AgentBot } from "./agents";
import { clearConversationDeletions, rememberConversationDeleted } from "./conversation-deleted";
import { storedPageDraft, storePageDraft } from "./drafts";
import { href } from "./router";

const bot = (over: Partial<AgentBot> = {}): AgentBot => ({ machineId: "studio", status: "idle", ...over });

describe("a bot's line", () => {
  afterEach(() => initI18n("zh-Hans"));

  it("is the question it asks, else the word for its state, else its newest words, else what it is for", async () => {
    await initI18n("en");
    const said = { previewText: "The nightly build is green.", bot: bot({ purpose: "Reviews pull requests" }) };
    expect(botLine({ ...said, bot: bot({ status: "needs_you", ask: "Merge the fix today?", needsYou: 1 }) })).toEqual({ state: "needs_you", text: "Merge the fix today?" });
    expect(botLine({ ...said, bot: bot({ status: "needs_you", needsYou: 2 }) })).toEqual({ state: "needs_you", text: "Needs you" });
    expect(botLine({ ...said, bot: bot({ status: "working" }) })).toEqual({ state: "working", text: "Working" });
    expect(botLine({ ...said, bot: bot({ status: "paused" }) })).toEqual({ state: "paused", text: "Paused" });
    expect(botLine({ ...said, bot: bot({ status: "unavailable" }) })).toEqual({ state: "unavailable", text: "Offline" });
    expect(botLine(said)).toEqual({ state: "idle", text: "The nightly build is green." });
    expect(botLine({ ...said, previewText: " " })).toEqual({ state: "idle", text: "Reviews pull requests" });
    expect(botLine({ bot: bot() })).toEqual({ state: "idle", text: "" });
  });

  it.each([
    ["zh-Hans", ["需要你", "进行中", "已暂停", "离线"]],
    ["ja", ["要対応", "作業中", "一時停止中", "オフライン"]],
  ] as const)("says the states in %s", async (language, words) => {
    await initI18n(language);
    expect(["needs_you", "working", "paused", "unavailable"].map((status) => botLine({ bot: bot({ status }) }).text)).toEqual(words);
  });

  it("works nothing out itself: a waiting count or a question changes no other state, and a state from a newer hub reads as at rest", async () => {
    await initI18n("en");
    expect(botLine({ bot: bot({ status: "working", needsYou: 3, ask: "Which branch?" }) })).toEqual({ state: "working", text: "Working" });
    expect(botLine({ previewText: "Done.", bot: bot({ status: "dreaming" }) })).toEqual({ state: "idle", text: "Done." });
  });
});

describe("the page a personal Agent's row opens", () => {
  it("is the bot's own chat on its computer, under its real address", () => {
    const to = agentRoute({ id: "bot_orca-1:endpoint", bot: bot({ sessionId: "6f1c/a b" }) });
    expect(to).toEqual({ name: "session", mid: "studio", sid: "6f1c/a b" });
    expect(href(to)).toBe("/s/studio/6f1c%2Fa%20b");
  });

  it("is its conversation page while no list has that chat, and for every other row", () => {
    for (const row of [{ id: "bot_orca-1:endpoint", bot: bot() }, { id: "bot_orca-1:endpoint", bot: bot({ machineId: "", sessionId: "6f1c" }) }, { id: "lark:a" }]) {
      expect(agentRoute(row)).toEqual({ name: "agents", id: row.id });
    }
  });

  it("lights the row for either address, and no row for a session of the same id on another computer", () => {
    const row = { id: "bot_orca-1:endpoint", bot: bot({ sessionId: "6f1c" }) };
    expect(agentRowOpen(row, "s:studio/6f1c")).toBe(true);
    expect(agentRowOpen(row, "a:bot_orca-1:endpoint")).toBe(true);
    expect(agentRowOpen(row, "s:laptop/6f1c")).toBe(false);
    expect(agentRowOpen({ id: "lark:a" }, "s:studio/6f1c")).toBe(false);
    expect(agentRowOpen({ id: "lark:a" }, "a:lark:a")).toBe(true);
  });
});

describe("words left on the conversation page", () => {
  const id = "bot_orca-1:endpoint";
  const chat = { name: "session", mid: "studio", sid: "6f1c" } as const;
  beforeEach(() => localStorage.clear());

  it("go along to the chat, once", () => {
    storePageDraft(personalAgentDraftKey(id), "Also check the changelog");
    takeDraftAlong(id, chat);
    expect(storedPageDraft("studio/6f1c")).toBe("Also check the changelog");
    expect(storedPageDraft(personalAgentDraftKey(id))).toBe("");
    takeDraftAlong(id, chat);
    expect(storedPageDraft("studio/6f1c")).toBe("Also check the changelog");
  });

  it("stay under what waits in the chat's own box, and where they are for a page that stays", () => {
    storePageDraft(personalAgentDraftKey(id), "Also check the changelog");
    takeDraftAlong(id, { name: "agents", id });
    expect(storedPageDraft(personalAgentDraftKey(id))).toBe("Also check the changelog");
    storePageDraft("studio/6f1c", "Ship it");
    takeDraftAlong(id, chat);
    expect(storedPageDraft("studio/6f1c")).toMatch(/^Ship it\n+Also check the changelog$/);
  });

  it("are not lost to a chat deleted here", () => {
    rememberConversationDeleted("studio", "6f1c");
    storePageDraft(personalAgentDraftKey(id), "Also check the changelog");
    takeDraftAlong(id, chat);
    expect(storedPageDraft(personalAgentDraftKey(id))).toBe("Also check the changelog");
    takeDraftAlong(id, { ...chat, sid: "7a20" });
    expect(storedPageDraft("studio/7a20")).toBe("Also check the changelog");
    clearConversationDeletions();
  });
});
