// @vitest-environment jsdom
// Export Diagnostics' Send To list shares Forward to's canonical identity: colliding slash-containing targets render as
// distinct rows without duplicate React keys.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("../../lib/dev-package", () => ({
  DEV_CATEGORIES: ["logs", "errors", "energy"],
  thisDevice: () => ({ platform: "web", browser: "Chrome", build: "test", hub_version: "test", utc_offset_minutes: 0 }),
  buildPackage: vi.fn(async () => new File(["zip"], "diag.zip")),
}));
vi.mock("../../lib/dev-mode", () => ({
  webBuild: () => "test",
  devRecorder: () => ({ flush: async () => {}, store: {} }),
  startDevMode: () => ({ flush: async () => {}, store: {} }),
}));
import { initI18n } from "../../i18n";
import { sessionRowKey } from "../../lib/child-sessions";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { DevExportDialog } from "./DevExportDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const at = (min: number) => new Date(Date.UTC(2026, 11, 10, 12, 0) - min * 60_000).toISOString();
const agent = (mid: string, sid: string, min: number): Session =>
  ({ machine_id: mid, session_id: sid, title: `agent ${mid}/${sid}`, cwd: `/code/${sid}`, status: "idle", state: "idle", updated_at: at(min) }) as Session;

let host: HTMLDivElement, root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  Object.assign(state, {
    loaded: true,
    features: [],
    version: "test",
    machines: [
      { id: "studio/eu", name: "Studio EU", online: true },
      { id: "studio", name: "Studio", online: true },
    ],
    sessions: { "studio/eu": [agent("studio/eu", "writer", 1)], studio: [agent("studio", "eu/writer", 2)] },
    sessionSummaries: [],
    assistant: { machine_id: "hub", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  vi.restoreAllMocks();
  await initI18n("zh-Hans");
});

describe("Send to from Export Diagnostics with colliding slash-containing ids", () => {
  it("renders both colliding targets under distinct React keys", async () => {
    const errors: string[] = [];
    vi.spyOn(console, "error").mockImplementation((...args: unknown[]) => { errors.push(args.map(String).join(" ")); });
    act(() => root.render(<DevExportDialog since={null} size={null} onClose={() => {}} />));
    await flush();
    const send = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-send"]')!;
    expect(send).toBeTruthy();
    await act(async () => { send.click(); await Promise.resolve(); await Promise.resolve(); });
    await flush();
    expect(document.querySelector("[data-dev-send]")).not.toBeNull();
    const keys = [...document.querySelectorAll<HTMLElement>("[data-dev-send] [data-forward-target]")].map((el) => el.dataset.forwardTarget);
    const first = sessionRowKey("studio/eu", "writer", "");
    const second = sessionRowKey("studio", "eu/writer", "");
    expect(keys.filter((k) => k === first || k === second).sort()).toEqual([first, second].sort());
    expect(errors.filter((m) => /same key/i.test(m))).toEqual([]);
  });
});
