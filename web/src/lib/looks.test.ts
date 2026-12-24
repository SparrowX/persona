// Lean looks (#16898, lib/looks.ts): defaults store nothing, unknown values read as default, and runningNow filters
// active terminal Agents on online computers.
import { beforeEach, describe, expect, it, vi } from "vitest";
import { splitAgentSessions } from "./agent-groups";
import type { AgentState, Machine, Session } from "./types";

vi.hoisted(() => {
  const kept = new Map<string, string>();
  (globalThis as Record<string, unknown>).localStorage = {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
    removeItem: (k: string) => void kept.delete(k),
    clear: () => kept.clear(),
    get length() { return kept.size; },
  };
});

import { isExtensionPageGroupId, isLookMode, look, LOOK_NAMES, runningNow, setLook } from "./looks";

const machines: Machine[] = [
  { id: "machine-on", name: "Online", online: true },
  { id: "machine-off", name: "Offline", online: false },
];

function session(id: string, state: AgentState, extra: Partial<Session> = {}): Session {
  return {
    machine_id: "machine-on",
    session_id: id,
    title: id,
    cwd: "/repo",
    status: state === "offline" ? "stopped" : "idle",
    state,
    ...extra,
  };
}

describe("lean looks", () => {
  beforeEach(() => localStorage.clear());

  it("start at their defaults, the page as it always was", () => {
    expect(LOOK_NAMES.map((n) => look(n))).toEqual(["full", "full", "full", "full"]);
  });

  it("keep a lean look in this browser and store nothing for the default", () => {
    setLook("main_chat", "plain");
    setLook("agents_view", "active");
    setLook("settings_view", "short");
    setLook("sidebar_view", "agents");
    expect(LOOK_NAMES.map((n) => look(n))).toEqual(["plain", "active", "short", "agents"]);
    expect(localStorage.length).toBe(4);
    for (const n of LOOK_NAMES) setLook(n, "full");
    expect(localStorage.length).toBe(0);
  });

  it("read an unknown value as the default and know each look's modes", () => {
    localStorage.setItem("persona.look.main-chat", "short");
    expect(look("main_chat")).toBe("full");
    expect(isLookMode("agents_view", "active")).toBe(true);
    expect(isLookMode("agents_view", "plain")).toBe(false);
  });
});

describe("runningNow", () => {
  it("keeps the Agents a terminal still has a pane for, on an online computer, not one a restart stopped", () => {
    const pane = (n: number) => ({ pane_id: `w1:p${n}` });
    const all = [
      session("working", "working", pane(1)),
      session("idle", "idle", pane(2)),
      session("waits", "needs_you", pane(3)),
      session("restarted", "unknown", { status: "interrupted", ...pane(4) }),
      session("restart-view", "idle", { ...pane(5), view: { phase: "error", reason: { kind: "restart_interrupted" }, rank: 10 } }),
      session("offline", "offline", pane(6)),
      session("machine-offline", "working", { machine_id: "machine-off", ...pane(7) }),
      session("no-pane", "idle"),
      session("cards-left", "needs_you"),
      session("feishu", "idle", { pane_id: "botmux:t1" }),
      session("desktop-codex", "working", { space_kind: "codex_app", ...pane(8) }),
    ];
    const { live } = splitAgentSessions(all, machines);
    expect(runningNow(live, machines).map((s) => s.session_id)).toEqual(["working", "idle", "waits"]);
  });
});

describe("isExtensionPageGroupId", () => {
  it("keeps only non-empty extension-owned group ids and excludes top-level and user u: groups (#40459)", () => {
    expect(isExtensionPageGroupId("")).toBe(false);
    expect(isExtensionPageGroupId("u:1")).toBe(false);
    expect(isExtensionPageGroupId("u:work")).toBe(false);
    expect(isExtensionPageGroupId("ext:mail")).toBe(true);
    expect(isExtensionPageGroupId("lark")).toBe(true);
  });
});
