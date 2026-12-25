// @vitest-environment jsdom
// A queued send that a Stop cancelled before the model read it: its row leaves the queue and the bubble says Cancelled
// from the hub's receipt, without a reload and without waiting for SENT_GRACE_MS.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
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
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { resetOutboxClaimsForTests, resetRestoredForTests, SENT_GRACE_MS, startOutboxRechecks } = await import("../../lib/outbox");
const { resetMessageFeedback } = await import("../../lib/message-send");
const { loadPages } = await import("../../lib/lazy-page");
const { preloadQueuePanel } = await import("../shell/chat/QueueStrip");
await Promise.all([loadPages(), preloadQueuePanel(), import("../../lib/outbox-receipts"), import("../../lib/interrupt-agent")]);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const FIRST = "Reply with blueberry";
const SECOND = "Reply with cloud";
const question: Item = { id: "u#0", seq: 10, role: "user", kind: "text", text: "Run a long foreground command.", ts: "2026-01-02T03:00:00Z" };

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;
let stopRechecks: () => void;
/** What the hub's receipt says of each message, by its words; unconfirmed until set. */
let receipts: Record<string, string>;
let ids: Record<string, string>;
let asked: string[];

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => { await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17); });
  }
}

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  resetRestoredForTests();
  resetOutboxClaimsForTests();
  resetMessageFeedback();
  setToken("tok");
  receipts = {};
  ids = {};
  asked = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  const chat: SyncCase = {
    name: "cancelled_send", description: "", chat: { machine_id: MID, session_id: SID, assistant: true }, devices: ["a"],
    start: { hub: { history: "h1", lines: [question], to_seq: 10, interactions: [], session: { state: "working" }, event_stream: "e1", event_seq: 0 } },
    steps: [], end: {},
  };
  hub = new SyncHub(chat, "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const op = /\/ops\/([^/?]+)$/.exec(url)?.[1];
    if (op) {
      const words = Object.keys(ids).find((w) => ids[w] === op)!;
      asked.push(words);
      const body = { id: op, kind: "message", state: "done", model_input: receipts[words] ?? "unconfirmed", created_at: "2026-01-02T03:05:00Z",
        target: { path: `/api/v1/sessions/${MID}/${SID}/messages` }, result: { status: 200, body: btoa(JSON.stringify({ ok: true, queued: true })) } };
      return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    if (url.endsWith("/messages")) {
      const sent = JSON.parse(String(init?.body)) as { text: string; client_msg_id: string };
      ids[sent.text] = sent.client_msg_id;
    }
    return hub.fetch(input, init);
  });
  stopRechecks = startOutboxRechecks();
  store.connect();
  await settle();
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
  await settle(100);
  await act(async () => { await vi.dynamicImportSettled(); });
  await settle(50);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  stopRechecks();
  for (const key of Object.keys(store.getState().outbox)) store.setOutbox(key, []);
  store.disconnect();
  store.reset();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
});

const queued = () => [...host.querySelectorAll("[data-queue-row]")].map((row) => row.textContent ?? "");
const bubble = (words: string) => host.querySelector<HTMLElement>(`[data-outbox="${ids[words]}"]`);
const accept = async (words: string) => {
  await act(async () => hub.reply({ device: "a", write: words, status: 200, body: { ok: true, queued: true } }));
  await settle();
};
async function send(words: string) {
  hub.expectSend(words, words);
  await act(async () => {
    const box = host.querySelector<HTMLTextAreaElement>("[data-composer-input]")!;
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, words);
    box.dispatchEvent(new Event("input", { bubbles: true }));
    box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  });
  await settle();
}
async function stop() {
  await act(async () => { host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.interrupt")}"]`)!.click(); });
  await settle();
}
async function push(state: string) {
  hub.apply({ session: { state } });
  await act(async () => hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...store.getSession(MID, SID)!, state, status: state }] }));
  await settle();
}
function expectCancelled(words: string) {
  expect(queued().join()).not.toContain(words);
  expect(bubble(words)?.textContent).toContain(t("lib-outbox.cancelled"));
}

describe("a queued send cancelled by a Stop", () => {
  it("says Cancelled and leaves the queue once the computer reports it", async () => {
    await send(FIRST);
    await accept(FIRST);
    await stop();
    await push("idle");
    await settle(400);
    expect(queued().join()).toContain(FIRST); // the report has not reached the hub
    receipts[FIRST] = "cancelled";
    await settle(1_500);
    expectCancelled(FIRST);
    expect(host.textContent!.split(FIRST)).toHaveLength(2);
    const reads = asked.length;
    await settle(40_000);
    expect(asked).toHaveLength(reads);
  });

  it("does when the cancellation comes before the answer to the send", async () => {
    await send(FIRST);
    receipts[FIRST] = "cancelled";
    await stop();
    await push("idle");
    await settle(40_000); // longer than one round of reads
    expect(asked).toEqual([]);
    await accept(FIRST);
    await settle(400);
    expectCancelled(FIRST);
  });

  it("does when a message sent right after the Stop keeps the chat working", async () => {
    await send(FIRST);
    await accept(FIRST);
    await stop();
    await send(SECOND);
    await accept(SECOND);
    receipts[FIRST] = "cancelled";
    await settle(1_500);
    expectCancelled(FIRST);
    expect(bubble(SECOND)).toBeNull();
    expect(queued().join()).toContain(SECOND);
  });

  it("does after a reconnect that missed the end of the turn", async () => {
    await send(FIRST);
    await accept(FIRST);
    await act(async () => hub.drop());
    await settle();
    receipts[FIRST] = "cancelled";
    hub.accepting = true;
    await settle(15_000);
    await act(async () => { const socket = hub.waiting[0]; if (socket) hub.open(socket, true); });
    await settle(1_500);
    expectCancelled(FIRST);
  });

  it("lets go when a read shows later", async () => {
    await send(FIRST);
    await accept(FIRST);
    receipts[FIRST] = "cancelled";
    await push("idle");
    await settle(400);
    expectCancelled(FIRST);
    receipts[FIRST] = "read";
    await act(async () => { window.dispatchEvent(new Event("focus")); });
    await settle(400);
    expect(bubble(FIRST)).toBeNull();
    expect(queued().join()).not.toContain(FIRST);
  });

  it("keeps the row while nothing says it was cancelled", async () => {
    await send(FIRST);
    await accept(FIRST);
    await push("idle");
    await settle(40_000);
    expect(queued().join()).toContain(FIRST);
    expect(bubble(FIRST)).toBeNull();
    expect(asked).toHaveLength(5);
    await settle(SENT_GRACE_MS - 40_000);
    expect(bubble(FIRST)?.textContent).not.toContain(t("lib-outbox.cancelled"));
  });
});
