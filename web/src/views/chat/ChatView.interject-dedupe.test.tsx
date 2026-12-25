// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";

const placements = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return { hideQueue: false };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("./conversation-chrome-placements", async (importOriginal) => {
  const real = await importOriginal<typeof import("./conversation-chrome-placements")>();
  return {
    ...real,
    projectConversationChrome: (...args: Parameters<typeof real.projectConversationChrome>) => {
      const chrome = real.projectConversationChrome(...args);
      return placements.hideQueue ? { ...chrome, showQueueStrip: false } : chrome;
    },
  };
});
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
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const QUEUE_TEXT = "插话：结束时回复 done2";
const question: Item = { id: "u#0", seq: 10, role: "user", kind: "text", text: "Run a long foreground command.", ts: "2026-01-02T03:00:00Z" };
const thinking: Item = { id: "p#thinking", seq: 11, role: "assistant", kind: "thinking", text: "Working...", ts: "2026-01-02T03:00:01Z" };
const interject: Item = { id: "q#0", seq: 12, role: "user", kind: "text", text: QUEUE_TEXT, queued: true, ts: "2026-01-02T03:00:02Z" };
const again: Item = { ...interject, id: "r#0", seq: 13, ts: "2026-01-02T03:00:03Z" };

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
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
  placements.hideQueue = false;
});

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => { await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17); });
  }
}

function makeCase(queued: string[], delivered: boolean): SyncCase {
  return {
    name: "interject_dedupe",
    description: "",
    chat: { machine_id: MID, session_id: SID, assistant: true },
    devices: ["a"],
    start: {
      hub: {
        history: "h1",
        lines: delivered ? [question, thinking, interject] : [question, thinking],
        to_seq: delivered ? 12 : 11,
        interactions: [],
        session: { state: "working", queued },
        event_stream: "e1",
        event_seq: 0,
      },
    },
    steps: [],
    end: {},
  };
}

async function mount(queued: string[], delivered = true) {
  hub = new SyncHub(makeCase(queued, delivered), "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => hub.fetch(input, undefined));
  store.connect();
  await settle();
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
  await settle(100);
  await act(async () => { await vi.dynamicImportSettled(); });
  await settle(50);
}

const queueRows = () => host.querySelectorAll("[data-queue-row]");
const currentSession = () => store.getSession(MID, SID)!;
async function pushQueue(queued: string[]) {
  const current = currentSession();
  await act(async () => {
    hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, queued }] });
  });
  await settle(50);
}

const note = () => t("chat-segmentview.queued");

describe("interjection delivery note", () => {
  it("keeps the queue actionable and restores the note when the matching row clears", async () => {
    await mount([QUEUE_TEXT]);
    expect(host.textContent!.split(QUEUE_TEXT)).toHaveLength(3);
    expect(host.textContent).toContain(t("chat-queuepanel.status"));
    expect(host.textContent).not.toContain(note());
    for (const action of ["queue-edit", "queue-delete", "send-now"]) {
      expect(queueRows()[0].querySelector(`[data-${action}]:enabled`)).not.toBeNull();
    }
    await pushQueue(["Another message"]);
    expect(queueRows()).toHaveLength(1);
    expect(host.textContent).toContain(note());
    await pushQueue([]);
    expect(queueRows()).toHaveLength(0);
    expect(host.textContent).toContain(note());
  });

  it("keeps both identical rows when the bubble arrives first", async () => {
    await mount([]);
    expect(host.textContent).toContain(note());
    await pushQueue([QUEUE_TEXT, QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(2);
    expect(host.textContent).not.toContain(note());
    await pushQueue([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(1);
    expect(host.textContent).not.toContain(note());
  });

  it.each([0, 1, 2])("keeps all %i remaining rows when the echo arrives late", async (count) => {
    await mount([QUEUE_TEXT, QUEUE_TEXT], false);
    expect(queueRows()).toHaveLength(2);
    await pushQueue(Array(count).fill(QUEUE_TEXT));
    await act(async () => {
      hub.push({ type: "items", machine_id: MID, session_id: SID, items: [interject], history: "h1", from_seq: 11, to_seq: 12 });
    });
    await settle(150);
    expect(queueRows()).toHaveLength(count);
    expect(host.textContent!.split(QUEUE_TEXT)).toHaveLength(count + 2);
    expect(host.textContent!.includes(note())).toBe(count === 0);
  });

  it("keeps the note when the queue strip is hidden", async () => {
    placements.hideQueue = true;
    await mount([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(0);
    expect(host.textContent).toContain(note());
  });

  it("keeps the note when a read-only footer leaves no place for the strip", async () => {
    await mount([QUEUE_TEXT]);
    expect(host.textContent).not.toContain(note());
    await act(async () => store.applyCompleteSessions([currentSession()], [], { readOnlySession: true }));
    await settle(50);
    expect(queueRows()).toHaveLength(0);
    expect(host.textContent).toContain(note());
  });

  it("leaves the note off only the newest bubbles, one per remaining row", async () => {
    await mount([QUEUE_TEXT, QUEUE_TEXT]);
    await act(async () => {
      hub.push({ type: "items", machine_id: MID, session_id: SID, items: [again], history: "h1", from_seq: 12, to_seq: 13 });
    });
    await settle(150);
    const bubbleNotes = () => ["q#0", "r#0"].map((id) => host.querySelector(`[data-items~="${id}"]`)!.textContent!.includes(note()));
    expect(queueRows()).toHaveLength(2);
    expect(bubbleNotes()).toEqual([false, false]);
    await pushQueue([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(1);
    expect(bubbleNotes()).toEqual([true, false]);
    await pushQueue([]);
    expect(bubbleNotes()).toEqual([true, true]);
  });
});
