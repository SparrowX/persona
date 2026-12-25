// @vitest-environment jsdom
// Assistant and Agent conversations offer `/goal` where supported, render GoalBar when `session.goal` is set,
// and expose direct GoalBar dialog actions only when the session supports `/goal` and accepts input.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ComposerCommand } from "../../lib/extension-prompts";
import type { Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  (g.CSS as { escape?: (s: string) => string } | undefined) ?? (g.CSS = {});
  (g.CSS as { escape?: (s: string) => string }).escape ??= (s: string) => s;
});

const captured = vi.hoisted(() => ({
  commands: undefined as ComposerCommand[] | undefined,
  transcript: {
    items: [], loading: false, error: "", hasMore: false, streaming: "",
    loadingEarlier: false, loadEarlier: async () => {}, expandFold: async () => {}, reload: vi.fn(),
  },
}));

vi.mock("./useTranscript", () => ({ useTranscript: () => captured.transcript }));
vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: ({ commands }: { commands?: ComposerCommand[] }) => {
    captured.commands = commands;
    return null;
  },
}));

const { ChatView } = await import("../shell/chat/ChatView");
const { setRoute } = await import("../../lib/feed");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const until = async (ok: () => boolean) => {
  for (let i = 0; i < 200 && !ok(); i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 5)); });
  }
};

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

function setTextareaValue(el: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(() => {
  localStorage.clear();
  captured.commands = undefined;
  Object.assign(getState(), {
    loaded: true,
    features: ["assistant_main_clear"],
    machines: [{ id: "hub", name: "Current computer", online: true }],
    assistant: { machine_id: "hub", main: "c1", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  setRoute("c1", null);
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

function renderAssistant(session: Partial<Session>, props: { offline?: string } = {}) {
  upsertSession({
    machine_id: "hub",
    session_id: "c1",
    title: "Persona",
    cwd: "/home/me/.persona/assistant",
    status: "idle",
    state: "idle",
    assistant: true,
    ...session,
  } as Session);
  act(() => root.render(<ChatView mid="hub" sid="c1" assistant offline={props.offline} />));
}

function renderAgent(session: Partial<Session>, props: { offline?: string } = {}) {
  upsertSession({
    machine_id: "hub",
    session_id: "s1",
    title: "Agent",
    cwd: "/repo",
    status: "idle",
    state: "idle",
    pane_id: "w1:p1",
    capabilities: { read: true, send: true, terminal: true },
    ...session,
  } as Session);
  act(() => root.render(<ChatView mid="hub" sid="s1" offline={props.offline} />));
}

describe("assistant /goal command and GoalBar", () => {
  it("lists /goal (inserting '/goal ') and lets Claude assistant conversations update and clear goals directly", async () => {
    const sent: Array<{ url: string; body: Record<string, unknown> }> = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/messages") && init?.method === "POST") {
        sent.push({ url, body: JSON.parse(String(init.body)) as Record<string, unknown> });
        return Promise.resolve(jsonResponse({ ok: true }));
      }
      return Promise.resolve(jsonResponse({}));
    }));

    renderAssistant({
      agent: "claude",
      status: "working",
      state: "working",
      goal: { objective: "All checks pass", status: "active" },
    });

    const goalCmd = captured.commands?.find((c) => c.word === "/goal");
    expect(goalCmd).toBeDefined();
    expect(goalCmd?.text).toBe("/goal ");

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    const bar = host.querySelector<HTMLButtonElement>('[data-goal-bar="active"]')!;
    expect(bar.textContent).toContain("All checks pass");

    await act(async () => bar.click());
    await until(() => Boolean(document.querySelector("[data-goal-dialog]")));

    // Claude Code assistant exposes edit/clear, never Codex pause/resume.
    expect(document.querySelector("[data-goal-pause]")).toBeNull();
    expect(document.querySelector("[data-goal-resume]")).toBeNull();

    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-edit]")!.click());
    const input = document.querySelector<HTMLTextAreaElement>("[data-goal-input]")!;
    act(() => setTextareaValue(input, "All checks\npass locally"));
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-save]")!.click());

    await until(() => sent.length === 1);
    expect(sent[0].body.text).toBe("/goal All checks pass locally");
    // /goal is a control command so running sessions do not pass steer or optimistically queue it.
    expect(sent[0].body.steer).toBeUndefined();
    expect(document.querySelector("[data-goal-dialog]")).toBeNull();
  });

  it("hides /goal and keeps GoalBar dialog read-only in a Codex assistant conversation", async () => {
    renderAssistant({
      agent: "codex",
      goal: { objective: "Keep tests green", status: "active" },
    });

    expect(captured.commands?.some((c) => c.word === "/goal")).toBe(false);

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    const bar = host.querySelector<HTMLButtonElement>('[data-goal-bar="active"]')!;
    expect(bar.textContent).toContain("Keep tests green");

    await act(async () => bar.click());
    await until(() => Boolean(document.querySelector("[data-goal-dialog]")));
    expect(document.querySelector("[data-goal-edit]")).toBeNull();
    expect(document.querySelector("[data-goal-clear]")).toBeNull();
    expect(document.querySelector("[data-goal-dialog]")?.textContent).not.toContain("/goal");
  });

  it("exposes pause and resume in GoalBar for writable Codex terminal Agents", async () => {
    const sent: string[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/messages") && init?.method === "POST") {
        sent.push((JSON.parse(String(init.body)) as { text: string }).text);
        return Promise.resolve(jsonResponse({ ok: true }));
      }
      return Promise.resolve(jsonResponse({}));
    }));

    renderAgent({
      agent: "codex",
      goal: { objective: "Ship refactor", status: "active" },
    });

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-goal-bar="active"]')!.click());
    await until(() => Boolean(document.querySelector("[data-goal-pause]")));

    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-pause]")!.click());
    await until(() => sent.length === 1);
    expect(sent[0]).toBe("/goal pause");

    renderAgent({
      agent: "codex",
      goal: { objective: "Ship refactor", status: "paused" },
    });
    await until(() => Boolean(host.querySelector('[data-goal-bar="paused"]')));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-goal-bar="paused"]')!.click());
    await until(() => Boolean(document.querySelector("[data-goal-resume]")));

    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-resume]")!.click());
    await until(() => sent.length === 2);
    expect(sent[1]).toBe("/goal resume");
  });

  it("keeps GoalBar dialog read-only when offline or when a task route is active", async () => {
    renderAssistant(
      { agent: "claude", goal: { objective: "Finish docs", status: "active" } },
      { offline: "Computer offline" },
    );

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-goal-bar="active"]')!.click());
    await until(() => Boolean(document.querySelector("[data-goal-dialog]")));
    expect(document.querySelector("[data-goal-edit]")).toBeNull();
    expect(document.querySelector("[data-goal-clear]")).toBeNull();

    // Online again, but an active task route must still withhold goal actions so /goal is never misrouted.
    setRoute("c1", "todo-1");
    renderAssistant({ agent: "claude", goal: { objective: "Finish docs", status: "active" } });
    expect(document.querySelector("[data-goal-edit]")).toBeNull();
    expect(document.querySelector("[data-goal-clear]")).toBeNull();
  });

  it("keeps GoalBar dialog open with draft and error notice when POST /messages fails with HTTP 500", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/messages") && init?.method === "POST") {
        return Promise.resolve(jsonResponse({ error: "server exploded" }, 500));
      }
      return Promise.resolve(jsonResponse({}));
    }));

    renderAssistant({
      agent: "claude",
      goal: { objective: "All checks pass", status: "active" },
    });

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-goal-bar="active"]')!.click());
    await until(() => Boolean(document.querySelector("[data-goal-edit]")));

    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-edit]")!.click());
    const input = document.querySelector<HTMLTextAreaElement>("[data-goal-input]")!;
    act(() => setTextareaValue(input, "Preserve this draft on 500"));
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-save]")!.click());

    await until(() => Boolean(document.querySelector("[data-goal-error]")));
    expect(document.querySelector("[data-goal-dialog]")).not.toBeNull();
    expect(document.querySelector<HTMLTextAreaElement>("[data-goal-input]")?.value).toBe("Preserve this draft on 500");
  });
});
