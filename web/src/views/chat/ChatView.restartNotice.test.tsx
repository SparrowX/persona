// @vitest-environment jsdom
// The turn a restart cut off, on the whole chat page: the notice says why there is no reply, so the page keeps one Retry
// and leaves out its own explanation, also after a reload. Without the notice an unanswered turn reads as before.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null, step: null, blocked: undefined, dialog: null, help() {}, confirm() {} }),
  ReadinessCard: () => null,
  ChatOnlyNote: () => null,
  FailureCard: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
  TaskDock: () => null,
  TaskQuestions: () => null,
}));

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const { getFeedState } = await import("../../lib/feed");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const question: Item = { id: "u#0", seq: 10, role: "user", kind: "text", text: "Summarize the logs", ts: "2026-01-02T03:00:00Z" };
const thinking: Item = { id: "p#thinking", seq: 11, role: "assistant", kind: "thinking", text: "Inspecting logs...", ts: "2026-01-02T03:00:01Z" };
function makeCase(session: Partial<Session>, lines: Item[] = [question, thinking]): SyncCase {
  return {
    name: "restart_notice",
    description: "",
    chat: { machine_id: MID, session_id: SID, assistant: true },
    devices: ["a"],
    start: {
      hub: {
        history: "h1",
        lines,
        to_seq: lines.at(-1)?.seq ?? 0,
        interactions: [],
        session: { state: "idle", status: "idle", assistant: true, ...session },
        event_stream: "e1",
        event_seq: 0,
      },
    },
    steps: [],
    end: {},
  };
}

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
  host = document.createElement("div");
  document.body.appendChild(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  store.disconnect();
  store.reset();
  Object.assign(getFeedState(), { feeds: {} });
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17);
    });
  }
}

const count = (words: string) => (host.textContent ?? "").split(words).length - 1;
const retries = () => [...host.querySelectorAll("button")].filter((b) => b.textContent === t("chat-lines.retry")).length;

async function open(body?: Record<string, unknown>) {
  hub = new SyncHub(makeCase({}), "a");
  FakeSocket.hub = hub;
  const items = body ? [{ id: "f1", conversation: SID, at: "2026-01-02T03:01:00Z", kind: "notice", body }] : [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/feed") && url.includes(SID)) {
      return new Response(JSON.stringify({ items }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    return hub.fetch(input, init);
  });
  store.connect();
  await settle();
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
  await settle(1000);
  await act(async () => { await vi.dynamicImportSettled(); });
  await settle(1000);
}

it("keeps one Retry and no second explanation beside a restart notice", async () => {
  const notice = { text: "Interrupted by a restart", cause: "restart" };
  await open(notice);
  expect(count(t("chat-empty-response.no_response"))).toBe(1);
  expect(count(t("chat-empty-response.no_response_hint"))).toBe(0);
  expect(retries()).toBe(1);

  await act(async () => root.unmount());
  store.disconnect();
  await open(notice);
  expect(count(t("chat-empty-response.no_response_hint"))).toBe(0);
  expect(retries()).toBe(1);
});

it.each([undefined, { text: "The scheduled task runs again" }])("explains an unanswered turn without a restart notice (%o)", async (body) => {
  await open(body);
  expect(count(t("chat-empty-response.no_response_hint"))).toBe(1);
  expect(retries()).toBe(1);
});
