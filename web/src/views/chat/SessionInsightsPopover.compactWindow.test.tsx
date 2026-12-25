// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
} from "../../lib/ui-placements-wire";
import type { Session } from "../../lib/types";
import {
  COMPACT_WINDOW_APPLY_GLOBAL,
  COMPACT_WINDOW_OVERRIDE,
  COMPACT_WINDOW_REGION,
} from "./compact-window-placements";
import { SessionInsightsPopover } from "./SessionInsightsPopover";

const mocks = vi.hoisted(() => ({
  features: [] as string[],
  api: vi.fn(),
  toast: vi.fn(),
  placements: undefined as PublicPlacements | undefined,
}));

vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) => select({ ...real.getState(), features: mocks.features }),
  };
});

vi.mock("../../lib/ui-placements-client", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ui-placements-client")>(),
  usePublicUIPlacements: () => mocks.placements,
}));

vi.mock("../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/api")>(),
  api: (...args: unknown[]) => mocks.api(...args),
}));

vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: (...args: unknown[]) => mocks.toast(...args),
}));

function enabledCompactWindowPlacements(applyGlobal = true): PublicPlacements {
  const bucket = {
    scope: uIPlacementScope("web:regular"),
    region_id: uIPlacementRegionID(COMPACT_WINDOW_REGION),
    entries: [
      { id: uIPlacementID(COMPACT_WINDOW_OVERRIDE), binding: { hosts: ["web"] }, visibility: "pinned" as const },
      { id: uIPlacementID(COMPACT_WINDOW_APPLY_GLOBAL), binding: { hosts: ["web"] }, visibility: applyGlobal ? ("pinned" as const) : ("hidden" as const) },
    ],
  };
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("assistant") },
      revision: uIPlacementRevision("r1"),
      baseline: [bucket],
      overrides: [],
    },
    recommendation: {
      digest: "test",
      baseline: [bucket],
    },
  };
}

const assistantSession: Session = {
  machine_id: "m1",
  session_id: "s-chat",
  title: "Assistant chat",
  cwd: "/code",
  status: "idle",
  agent: "claude",
  launcher: "gw",
  model: "claude-opus-4-6",
  assistant: true,
  context_tokens: 120_000,
  context_window: 1_000_000,
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  mocks.features = [];
  mocks.api.mockReset().mockResolvedValue({});
  mocks.toast.mockReset();
  mocks.placements = enabledCompactWindowPlacements(true);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  host.remove();
});

async function mount(node: React.ReactNode) {
  await act(async () => {
    root.render(node);
  });
}

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

describe("SessionInsightsPopover compact-window controls", () => {
  it("stays hidden by default when the UI placement is absent or hidden", async () => {
    mocks.placements = undefined;
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={assistantSession} assistant onClose={() => {}} />);
    await flush();
    expect(document.querySelector("[data-insights-compact-window]")).toBeNull();
    expect(mocks.api).not.toHaveBeenCalledWith(expect.stringContaining("/compact-window"), expect.anything());
  });

  it("updates only the conversation endpoint on chip click and reveals 'Use for all chats' only when differing from global", async () => {
    mocks.api.mockImplementation(async (url: string, opts?: { method?: string; json?: Record<string, unknown> }) => {
      if (url.includes("/compact-window") && (!opts?.method || opts.method === "GET")) {
        return { override: null, global: 400_000, inherits_global: true, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url.includes("/compact-window") && opts?.method === "PUT") {
        return { ok: true, override: opts.json?.override ?? null, global: 400_000, inherits_global: true, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url.includes("/compact-window") && opts?.method === "DELETE") {
        return { ok: true, override: null, global: 400_000, inherits_global: true, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url === "/assistant" && opts?.method === "PUT") {
        return { main_compact_window: opts.json?.main_compact_window };
      }
      return {};
    });

    await mount(<SessionInsightsPopover anchor={{ current: host }} session={assistantSession} assistant onClose={() => {}} />);
    await flush();

    const section = document.querySelector<HTMLElement>("[data-insights-compact-window]");
    expect(section).not.toBeNull();
    expect(section?.querySelector('[data-compact-window-option="global"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(section?.querySelector("[data-compact-window-apply-global]")).toBeNull();
    expect(section?.querySelector("[data-compact-window-hint]")?.textContent).toBe(t("chat-sessioninsights.compact_window_hint"));

    // Selecting 600K updates ONLY the conversation endpoint, never global /assistant.
    const btn600 = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="600000"]')!;
    await act(async () => {
      btn600.click();
    });
    await flush();

    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/s-chat/compact-window",
      { method: "PUT", json: { machine_id: "m1", override: 600_000 } },
    );
    expect(mocks.api).not.toHaveBeenCalledWith("/assistant", expect.anything());
    expect(btn600.getAttribute("aria-pressed")).toBe("true");

    // Because 600K != global 400K, "Use for all chats" appears.
    const applyGlobal = section!.querySelector<HTMLButtonElement>("[data-compact-window-apply-global]");
    expect(applyGlobal).not.toBeNull();
    expect(applyGlobal?.textContent).toBe(t("chat-sessioninsights.compact_window_use_global"));

    // Selecting 400K (equal to global) hides "Use for all chats".
    const btn400 = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="400000"]')!;
    await act(async () => {
      btn400.click();
    });
    await flush();
    expect(section!.querySelector("[data-compact-window-apply-global]")).toBeNull();

    // Selecting Launcher default (0) differs from global 400K -> "Use for all chats" appears again.
    const btnLauncher = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="0"]')!;
    await act(async () => {
      btnLauncher.click();
    });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/s-chat/compact-window",
      { method: "PUT", json: { machine_id: "m1", override: 0 } },
    );

    // Clicking "Use for all chats" updates global assistant.main_compact_window and hides the button.
    const applyGlobalZero = section!.querySelector<HTMLButtonElement>("[data-compact-window-apply-global]")!;
    expect(applyGlobalZero).not.toBeNull();
    await act(async () => {
      applyGlobalZero.click();
    });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith("/assistant", { method: "PUT", json: { main_compact_window: 0 } });
    expect(section!.querySelector("[data-compact-window-apply-global]")).toBeNull();
    expect(mocks.toast).toHaveBeenCalledWith(t("chat-sessioninsights.compact_window_global_saved"));

    // Clicking Global clears the per-conversation override via DELETE.
    const btnGlobal = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="global"]')!;
    await act(async () => {
      btnGlobal.click();
    });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/s-chat/compact-window?machine_id=m1",
      { method: "DELETE" },
    );
    expect(btnGlobal.getAttribute("aria-pressed")).toBe("true");
  });

  it("shows Launcher default as active (without a Global chip) on ordinary non-tracked assistant chats", async () => {
    mocks.api.mockImplementation(async (url: string, opts?: { method?: string; json?: Record<string, unknown> }) => {
      if (url.includes("/compact-window") && (!opts?.method || opts.method === "GET")) {
        return { override: null, global: 400_000, inherits_global: false, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url.includes("/compact-window") && opts?.method === "PUT") {
        return { ok: true, override: opts.json?.override ?? null, global: 400_000, inherits_global: false, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url.includes("/compact-window") && opts?.method === "DELETE") {
        return { ok: true, override: null, global: 400_000, inherits_global: false, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      return {};
    });

    await mount(<SessionInsightsPopover anchor={{ current: host }} session={assistantSession} assistant onClose={() => {}} />);
    await flush();

    const section = document.querySelector<HTMLElement>("[data-insights-compact-window]");
    expect(section).not.toBeNull();
    expect(section?.querySelector('[data-compact-window-option="global"]')).toBeNull();
    const btnLauncher = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="0"]')!;
    expect(btnLauncher.getAttribute("aria-pressed")).toBe("true");
    expect(section?.querySelector("[data-compact-window-apply-global]")).toBeNull();

    // Selecting 600K stores an explicit override on this ordinary chat.
    const btn600 = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="600000"]')!;
    await act(async () => {
      btn600.click();
    });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/s-chat/compact-window",
      { method: "PUT", json: { machine_id: "m1", override: 600_000 } },
    );
    expect(btn600.getAttribute("aria-pressed")).toBe("true");
    expect(section?.querySelector("[data-compact-window-apply-global]")).not.toBeNull();

    // Clicking Launcher default clears the override via DELETE back to ordinary launcher-default behavior.
    await act(async () => {
      btnLauncher.click();
    });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/s-chat/compact-window?machine_id=m1",
      { method: "DELETE" },
    );
    expect(btnLauncher.getAttribute("aria-pressed")).toBe("true");
    expect(section?.querySelector("[data-compact-window-apply-global]")).toBeNull();
  });

  it("allows clearing a stored explicit 0 override by clicking the active default chip on an ordinary chat", async () => {
    mocks.api.mockImplementation(async (url: string, opts?: { method?: string }) => {
      if (url.includes("/compact-window") && (!opts?.method || opts.method === "GET")) {
        return { override: 0, global: 400_000, inherits_global: false, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url.includes("/compact-window") && opts?.method === "DELETE") {
        return { ok: true, override: null, global: 400_000, inherits_global: false, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      return {};
    });

    await mount(<SessionInsightsPopover anchor={{ current: host }} session={assistantSession} assistant onClose={() => {}} />);
    await flush();

    const section = document.querySelector<HTMLElement>("[data-insights-compact-window]");
    expect(section).not.toBeNull();
    const btnDefault = section!.querySelector<HTMLButtonElement>('[data-compact-window-option="0"]')!;
    expect(btnDefault.getAttribute("aria-pressed")).toBe("true");
    mocks.api.mockClear();

    // The default chip is active for an explicit 0, but clicking it must still DELETE the stored override.
    await act(async () => {
      btnDefault.click();
    });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/s-chat/compact-window?machine_id=m1",
      { method: "DELETE" },
    );
    expect(mocks.api).not.toHaveBeenCalledWith(
      expect.stringContaining("/compact-window"),
      expect.objectContaining({ method: "PUT" }),
    );
    expect(mocks.api).not.toHaveBeenCalledWith(expect.stringContaining("/api/v1"), expect.anything());

    // Once cleared (override null), re-clicking the default chip is a no-op.
    mocks.api.mockClear();
    await act(async () => {
      btnDefault.click();
    });
    await flush();
    expect(mocks.api).not.toHaveBeenCalled();
  });

  it("handles permission errors on 'Use for all chats' via toast without mutating global state", async () => {
    mocks.api.mockImplementation(async (url: string, opts?: { method?: string }) => {
      if (url.includes("/compact-window") && (!opts?.method || opts.method === "GET")) {
        return { override: 200_000, global: 400_000, inherits_global: true, supported: true, launcher: "gw", model: "claude-opus-4-6" };
      }
      if (url === "/assistant" && opts?.method === "PUT") {
        throw new Error("forbidden");
      }
      return {};
    });

    await mount(<SessionInsightsPopover anchor={{ current: host }} session={assistantSession} assistant onClose={() => {}} />);
    await flush();

    const applyGlobal = document.querySelector<HTMLButtonElement>("[data-compact-window-apply-global]")!;
    expect(applyGlobal).not.toBeNull();
    await act(async () => {
      applyGlobal.click();
    });
    await flush();

    expect(mocks.toast).toHaveBeenCalledWith(
      t("chat-sessioninsights.compact_window_save_failed", { error: "forbidden" }),
      "error",
    );
    expect(document.querySelector("[data-compact-window-apply-global]")).not.toBeNull();
  });

  it("hides the compact-window control for unsupported launchers (e.g. AGY) and non-assistant sessions", async () => {
    mocks.api.mockImplementation(async (url: string) => {
      if (url.includes("/compact-window")) {
        return { override: null, global: 400_000, supported: false, launcher: "agy", model: "gemini-3-pro" };
      }
      return {};
    });

    await mount(
      <SessionInsightsPopover
        anchor={{ current: host }}
        session={{ ...assistantSession, agent: "agy", launcher: "agy" }}
        assistant
        onClose={() => {}}
      />,
    );
    await flush();
    expect(document.querySelector("[data-insights-compact-window]")).toBeNull();

    // Non-assistant Agent session does not even query /compact-window.
    mocks.api.mockClear();
    await mount(
      <SessionInsightsPopover
        anchor={{ current: host }}
        session={{ ...assistantSession, assistant: false }}
        onClose={() => {}}
      />,
    );
    await flush();
    expect(document.querySelector("[data-insights-compact-window]")).toBeNull();
    expect(mocks.api).not.toHaveBeenCalledWith(expect.stringContaining("/compact-window"), expect.anything());
  });
});
