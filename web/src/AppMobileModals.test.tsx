// @vitest-environment jsdom
// Narrow screens show the sidebar drawer and the side panel as two overlays of the same page. Only one modal may be
// open at a time: opening the drawer or the side panel closes the other (including via Meta+B and locateInSidebar),
// Escape always closes the visible overlay, and <main> stays inert exactly while one is open.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
  window.matchMedia = ((query: string) => ({
    matches: query === "(max-width: 1023px)" || query === "(max-width: 767px)" || query === "(max-width: 639px)",
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});
vi.mock("./views/shell/navigation/Sidebar", () => ({
  Sidebar: () => <button type="button" data-sidebar-item>Sidebar item</button>,
  SidebarRail: () => null,
}));
vi.mock("./views/Home", () => ({ Home: () => <div data-home /> }));
vi.mock("./views/shell/chat/ChatView", () => ({ ChatView: () => null }));
vi.mock("./views/session/FilesPanel", () => ({
  FilesPanel: ({ onClose }: { onClose: () => void }) => (
    <div data-files-panel>
      <button type="button" onClick={onClose}>Close files</button>
      <button type="button">Files action</button>
    </div>
  ),
}));
vi.mock("./views/UsagePopover", () => ({
  UsagePopover: () => null,
  UsagePanel: () => <div data-usage-panel><button type="button">Usage action</button></div>,
}));
vi.mock("./views/shell/overlays/Palette", () => ({ Palette: () => null }));
vi.mock("./views/NewAgent", () => ({ NewAgent: () => null }));
vi.mock("./pages/staged-new-agent/StagedNewAgentPage", () => ({
  StagedNewAgentPage: () => null,
  StagedNewAgentRoute: () => null,
}));
vi.mock("./views/shell/overlays/NewWorktreeHost", () => ({ NewWorktreeHost: () => null }));
vi.mock("./views/shell/overlays/SplitStage", () => ({ SplitStage: () => null }));
vi.mock("./views/shell/overlays/ShortcutHelp", () => ({ ShortcutHelp: () => null }));
vi.mock("./lib/error-hook", async (load) => ({
  ...(await load<typeof import("./lib/error-hook")>()),
  reportBoundary: () => {},
}));
vi.mock("./lib/store", async (load) => ({
  ...(await load<typeof import("./lib/store")>()),
  connect: () => {},
  disconnect: () => {},
}));
const shortcuts = vi.hoisted(() => ({ platform: "mac" as "mac" | "other" }));
vi.mock("./lib/platform", async (load) => ({
  ...(await load<typeof import("./lib/platform")>()),
  currentPlatform: () => shortcuts.platform,
}));
import { App } from "./App";
import { setToken } from "./lib/api";
import { closePanel } from "./lib/panel";
import { clearSidebarLocate, locateInSidebar } from "./lib/sidebar-api";
import { refresh, reset } from "./lib/store";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const until = async (check: () => void) => {
  for (let i = 0; i < 500; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
    try {
      return check();
    } catch {
      // not yet
    }
  }
  check();
};
const main = () => host.querySelector<HTMLElement>("[data-app-shell] > main")!;
// React writes inert as the boolean attribute; jsdom does not reflect it as a property, so assert the real attribute.
const mainInert = () => main().hasAttribute("inert");
const drawer = () => host.querySelector<HTMLElement>("[data-sidebar-column]");
const drawerOpen = () =>
  drawer()?.getAttribute("role") === "dialog" &&
  drawer()?.getAttribute("aria-modal") === "true" &&
  drawer()?.classList.contains("translate-x-0") === true;
const panel = () => host.querySelector<HTMLElement>("aside[data-side-panel]");
const panelOpen = () => Boolean(panel());

async function press(key: string, mods: { mod?: boolean; alt?: boolean } = {}) {
  const mac = shortcuts.platform === "mac";
  const event = new KeyboardEvent("keydown", {
    key,
    code: `Key${key.toUpperCase()}`,
    metaKey: Boolean(mods.mod) && mac,
    ctrlKey: Boolean(mods.mod) && !mac,
    altKey: Boolean(mods.alt),
    bubbles: true,
    cancelable: true,
  });
  await act(async () => { window.dispatchEvent(event); });
  return event;
}
async function pressEscape() {
  const event = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  await act(async () => { (document.activeElement ?? document.body).dispatchEvent(event); });
  return event;
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  setToken("tok");
  history.replaceState(null, "", "/s/mac/s1");
  // jsdom lays nothing out; make focus queries treat shown controls as laid out.
  vi.spyOn(Element.prototype, "getClientRects").mockImplementation(function (this: Element) {
    return (this.matches(".hidden") ? [] : [{}]) as unknown as DOMRectList;
  });
  const answers: Record<string, unknown> = {
    "/api/v1/machines": { machines: [{ id: "mac", name: "Mac", online: true }] },
    "/api/v1/sessions": {
      sessions: [{ machine_id: "mac", session_id: "s1", title: "Agent", state: "working", status: "working", cwd: "/demo", updated_at: "2026-11-28T08:00:00Z" }],
    },
    "/api/v1/assistant": { machine_id: "mac", main: "main", conversations: [], tasks: [], memory: [] },
    "/api/v1/todos": { todos: [] },
    "/api/v1/workspaces": { workspaces: [] },
    "/api/v1/extensions/ui": { slots: [] },
  };
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(answers[new URL(url, "http://x").pathname] ?? {}), { headers: { "Content-Type": "application/json" } }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  clearSidebarLocate();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function start() {
  await act(() => refresh());
  await act(async () => root.render(<App />));
  await flush();
  await until(() => expect(main()).not.toBeNull());
}

describe("narrow sidebar drawer and side panel coordination", () => {
  it("drawer + Meta+B: opening the side panel closes the drawer, Escape closes the panel and <main> inert tracks the modal", async () => {
    await start();
    expect(mainInert()).toBe(false);
    expect(drawerOpen()).toBe(false);
    expect(panelOpen()).toBe(false);

    await press("b", { mod: true, alt: true }); // Mod+Alt+B opens the sidebar drawer
    await until(() => expect(drawerOpen()).toBe(true));
    expect(mainInert()).toBe(true);

    await press("b", { mod: true }); // Mod+B opens the side panel over the page
    await until(() => expect(panelOpen()).toBe(true));
    await until(() => expect(drawerOpen()).toBe(false));
    expect(panel()!.getAttribute("role")).toBe("dialog");
    expect(panel()!.getAttribute("aria-modal")).toBe("true");
    expect(panel()!.contains(document.activeElement)).toBe(true);
    expect(mainInert()).toBe(true);

    await pressEscape();
    await until(() => expect(panelOpen()).toBe(false));
    await until(() => expect(mainInert()).toBe(false));
    expect(drawerOpen()).toBe(false);
  });

  it("side panel then locateInSidebar: the panel closes, the drawer opens and <main> stays inert without a stale unlock", async () => {
    await start();
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    expect(mainInert()).toBe(true);

    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    await until(() => expect(drawerOpen()).toBe(false));
    expect(mainInert()).toBe(true);

    // The desktop "locate in sidebar" path opens the narrow drawer while the side panel is still open.
    act(() => void locateInSidebar({ key: "j:s1", session: { machineId: "mac", sessionId: "s1" } }));
    await until(() => expect(drawerOpen()).toBe(true));
    await until(() => expect(panelOpen()).toBe(false));
    expect(drawer()!.contains(document.activeElement)).toBe(true);
    expect(mainInert()).toBe(true); // drawer open => page inert; never rewritten false by a closing panel

    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    await until(() => expect(mainInert()).toBe(false));
  });

  it("repeated alternation keeps <main> inert bound to the actual open modal", async () => {
    await start();
    for (let step = 0; step < 2; step++) {
      await press("b", { mod: true, alt: true });
      await until(() => expect(drawerOpen()).toBe(true));
      expect(mainInert()).toBe(true);

      await press("b", { mod: true });
      await until(() => expect(panelOpen()).toBe(true));
      await until(() => expect(drawerOpen()).toBe(false));
      expect(mainInert()).toBe(true);

      await pressEscape();
      await until(() => expect(panelOpen()).toBe(false));
      expect(mainInert()).toBe(false);
    }
  });
});
