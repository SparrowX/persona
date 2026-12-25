// @vitest-environment jsdom
// Bots in the real sidebar, over the real REST client (#41197): a row follows the hub's answers and the `agents` event,
// opens the bot's own chat, stays lit while that chat is open whatever the Agents list shows, and keeps its pin and its
// "Remove from list".
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
import { initI18n, t } from "../i18n";
import { agentsChanged, personalAgentDraftKey, refreshAgentSessions, resetAgents, type AgentBot, type AgentSession } from "../lib/agents";
import { storedPageDraft, storePageDraft } from "../lib/drafts";
import type { Route } from "../lib/router";
import { sidebarScrollHeld, stepSidebarRow } from "../lib/sidebar-api";
import { resetSidebarRowDisplay, setSidebarRowDisplayOption } from "../lib/sidebar-display";
import { stateCount, stateName } from "../lib/state-labels";
import { refresh, reset } from "../lib/store";
import { Sidebar } from "./shell/navigation/Sidebar";
import { NAV_CONVERSATION_ROW_SECONDARY_HINTS, NAV_CONVERSATION_ROW_TIMESTAMP } from "./sidebar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const bot = (key: string, title: string, over: Partial<AgentBot> = {}): AgentSession => ({
  id: `bot_${key}:endpoint`, source: `bot_${key}`, sessionKey: "endpoint", accountId: key, provider: "bot", title, kind: "bot", canSend: true, unreadCount: 0,
  rankTimeMs: 2, bot: { machineId: "studio", sessionId: `chat-${key}`, agent: "claude", status: "idle", ...over },
});
const other: AgentSession = { id: "example:keep", source: "example", sessionKey: "keep", provider: "example", title: "Weekly brief", canSend: true, unreadCount: 0, rankTimeMs: 1 };
const response = (body: unknown) => new Response(JSON.stringify(body));
let host: HTMLDivElement, root: Root;
let listed: AgentSession[];
let posts: string[];
const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
const rows = () => [...host.querySelectorAll<HTMLAnchorElement>("aside a")];
const rowOf = (title: string, at = 0) => rows().filter((a) => a.textContent?.includes(title))[at];
const draw = async (route: Route) => {
  await act(async () => root.render(<Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetAgents();
  listed = [bot("research", "Research bot"), bot("review", "Review bot", { sessionId: undefined }), other];
  posts = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const path = new URL(url, "https://example.invalid").pathname;
    if (init?.method === "POST") posts.push(path);
    if (init?.method === "PUT") return new Response(init.body as string); // the hub keeps the pins it is sent
    if (path === "/api/v1/agents/sessions") return response({ sessions: listed });
    if (path === "/api/v1/agents") return response({ sources: listed.map((s) => ({ source: s.source, enabled: true })) });
    if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }] });
    // the bot's chat is a session of its computer like any other
    if (path === "/api/v1/sessions") return response({ sessions: [{ machine_id: "studio", session_id: "chat-research", title: "Nightly notes", cwd: "/home/example", status: "working", state: "working" }] });
    return response({});
  });
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => { await refreshAgentSessions(); });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.querySelectorAll("[role=menu]").forEach((m) => m.remove());
  reset();
  resetAgents();
  vi.unstubAllGlobals();
});

describe("a bot in the sidebar", () => {
  it("follows the agents event: the question, then Working, with nothing else drawn again", async () => {
    await draw({ name: "home" });
    expect(rowOf("Research bot").querySelector("[data-bot-line]")).toBeNull();
    listed = [bot("research", "Research bot", { status: "needs_you", needsYou: 1, ask: "Merge the fix today?" }), ...listed.slice(1)];
    await act(async () => agentsChanged([listed[0].id]));
    await flush();
    expect(rowOf("Research bot").textContent).toContain("Merge the fix today?");
    listed = [bot("research", "Research bot", { status: "working" }), ...listed.slice(1)];
    await act(async () => agentsChanged([listed[0].id]));
    await flush();
    expect(rowOf("Research bot").querySelector("[data-bot-line]")?.textContent).toBe(stateName("working"));
    expect(rowOf("Weekly brief").querySelector("[data-bot-line]")).toBeNull();
  });

  it("opens its chat on a plain click with the words left on its page, and leaves a modified click to the browser", async () => {
    storePageDraft(personalAgentDraftKey(listed[0].id), "Also check the changelog");
    await draw({ name: "home" });
    const row = rowOf("Research bot");
    expect(row.getAttribute("href")).toBe("/s/studio/chat-research");
    const held = new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true });
    row.addEventListener("click", (e) => { expect(e.defaultPrevented).toBe(false); }, { once: true });
    await act(async () => { row.dispatchEvent(held); });
    expect(held.defaultPrevented).toBe(false);
    expect(location.pathname).toBe("/");
    await act(async () => row.click());
    expect(location.pathname).toBe("/s/studio/chat-research");
    expect(storedPageDraft("studio/chat-research")).toBe("Also check the changelog");
    // its session's own row in the Agents list does not pull the sidebar away from the row just pressed
    expect(sidebarScrollHeld("s:studio/chat-research")).toBe(true);
    await act(async () => rowOf("Review bot").click());
    expect(location.pathname).toBe("/a/bot_review%3Aendpoint");
  });

  it("is lit while its chat is open, with or without a row for that chat in the Agents list", async () => {
    await draw({ name: "session", mid: "studio", sid: "chat-research" });
    expect(rows().filter((a) => a.getAttribute("aria-current") === "page").map((a) => a.getAttribute("href"))).toEqual(["/s/studio/chat-research"]);
    await act(async () => { await refresh(); });
    await flush();
    expect(rowOf("Nightly notes")).toBeTruthy();
    expect(rowOf("Research bot").getAttribute("aria-current")).toBe("page");
    expect(rowOf("Nightly notes").getAttribute("aria-current")).toBe("page");
    expect(rowOf("Review bot").getAttribute("aria-current")).toBeNull();
  });

  it("keeps to the sidebar's row display: no line without its hints, no time without its timestamps, always the count", async () => {
    listed = [bot("research", "Research bot", { status: "needs_you", needsYou: 2, ask: "Merge the fix today?" }), { ...bot("review", "Review bot"), previewText: "All green.", rankTimeMs: Date.now() - 300_000 }];
    await act(async () => { await refreshAgentSessions(); });
    await draw({ name: "home" });
    const placed = (id: string) => rows().filter((a) => a.querySelector(`[data-ui-placement="${id}"]`)).map((a) => a.getAttribute("href"));
    expect(placed(NAV_CONVERSATION_ROW_SECONDARY_HINTS)).toEqual(["/s/studio/chat-review", "/s/studio/chat-research"]); // the newest first
    expect(placed(NAV_CONVERSATION_ROW_TIMESTAMP)).toEqual(["/s/studio/chat-review"]);
    act(() => { setSidebarRowDisplayOption("secondaryHints", false); setSidebarRowDisplayOption("timestamp", false); });
    expect(rowOf("Research bot").querySelector("[data-bot-line], time")).toBeNull();
    expect(rowOf("Review bot").querySelector("[data-bot-line], time")).toBeNull();
    expect(rowOf("Research bot").querySelector(`[title="${stateCount("needs_you", 2)}"]`)).toBeTruthy();
    act(() => resetSidebarRowDisplay());
    expect(rowOf("Review bot").querySelector("[data-bot-line]")?.textContent).toBe("All green.");
  });

  it("lets the previous / next row shortcut walk past a chat that has two rows", async () => {
    vi.spyOn(HTMLElement.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
    Element.prototype.scrollIntoView ??= () => {};
    await act(async () => { await refresh(); });
    await draw({ name: "home" });
    const second = rowOf("Nightly notes");
    await act(async () => second.click());
    await draw({ name: "session", mid: "studio", sid: "chat-research" });
    // both are the open page; the walk goes on from the one pressed, not from the bot's row above it
    const pressed = vi.fn();
    host.addEventListener("click", (e) => pressed((e.target as Element).closest("a")), true);
    await act(async () => { stepSidebarRow(-1); });
    const all = rows();
    expect(all.indexOf(pressed.mock.lastCall![0])).toBeGreaterThan(all.indexOf(rowOf("Research bot")));
    vi.restoreAllMocks();
  });

  it("keeps its pin and Remove from list", async () => {
    await draw({ name: "home" });
    await act(async () => rowOf("Review bot").closest("div")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.pin")}"]`)!.click());
    await flush();
    expect(host.textContent).toContain(t("lib-agents.pinned"));
    expect(rows().indexOf(rowOf("Review bot"))).toBeLessThan(rows().indexOf(rowOf("Research bot")));
    await act(async () => rowOf("Research bot").closest("div")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true })));
    await act(async () => vi.dynamicImportSettled());
    await flush();
    const item = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((b) => b.textContent?.includes(t("lib-agents.remove")));
    listed = listed.slice(1);
    await act(async () => item!.click());
    await flush();
    expect(posts).toContain("/api/v1/agents/sessions/bot_research%3Aendpoint/hide");
    expect(rowOf("Research bot")).toBeUndefined();
  });
});
