// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { getState, reset } from "../../lib/store";
import { SafetyApprovalsSettings } from "./SafetyApprovalsSettings";

vi.hoisted(() => {
  window.matchMedia ??= ((media: string) => ({
    media,
    matches: false,
    addEventListener() {},
    removeEventListener() {},
  })) as unknown as typeof window.matchMedia;
});
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

describe("Unified three-tier permission configuration (SafetyApprovalsSettings)", () => {
  let host: HTMLDivElement;
  let root: Root;
  let currentTier: string;
  let writes: { manager: string | null; body: Record<string, unknown> }[];

  beforeEach(async () => {
    await initI18n("en");
    reset();
    currentTier = "default";
    writes = [];
    Object.assign(getState(), {
      features: ["model_roles"],
      assistant: {
        manager: "assistant",
        collaboration_roles: true,
        permission_tier: currentTier,
        permission_tier_explicit: true,
        permission_tiers: ["default", "acceptEdits", "auto", "bypassPermissions"],
      },
    });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/model-config") {
        return json({
          permission_tier: currentTier,
          default_permission_mode: currentTier,
          providers: [{ id: "launcher.claude", name: "Claude", kind: "launcher", agent: "claude" }],
          purposes: [
            {
              id: "agent.new",
              name: "New Agent",
              group: "Agents",
              kind: "launcher",
              launch: "engine",
              revision: 1,
              fields: ["provider", "model", "effort", "permission_mode"],
              provider_ids: ["launcher.claude"],
              override: { provider: "launcher.claude" },
              effective: { provider: "launcher.claude", permission_mode: currentTier },
            },
            {
              id: "assistant",
              name: "New Persona chats",
              group: "Main chat",
              kind: "launcher",
              launch: "headless",
              revision: 1,
              fields: ["provider", "model", "effort", "permission_mode"],
              provider_ids: ["launcher.claude"],
              override: { provider: "launcher.claude" },
              effective: { provider: "launcher.claude", permission_mode: currentTier },
            },
          ],
        });
      }
      if (path === "/api/v1/assistant") {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as Record<string, unknown>;
          writes.push({ manager: new Headers(init.headers).get(MANAGER_HEADER), body });
          if (typeof body.permission_tier === "string") currentTier = body.permission_tier;
        }
        return json({
          manager: "assistant",
          permission_tier: currentTier,
          permission_tier_explicit: true,
          permission_tiers: ["default", "acceptEdits", "auto", "bypassPermissions"],
          default_permission_mode: currentTier,
          orchestration_policy: currentTier === "bypassPermissions" ? "autonomous" : "guided",
          auto_approve_reversible_settings: currentTier === "auto" || currentTier === "bypassPermissions",
          approval_plain_explain: false,
        });
      }
      throw new Error(`Unexpected request: ${path}`);
    }));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    reset();
    await initI18n("zh-Hans");
  });

  it("renders a single four-tier control, hides redundant purpose/role/reversible controls, and confirms Full access escalation", async () => {
    await act(async () => root.render(<SafetyApprovalsSettings manager="assistant" />));
    await flush();

    // Exactly one four-tier control is rendered; legacy duplicate controls are hidden.
    expect(host.querySelector('[data-testid="unified-permission-tier"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="safety-global-default-select"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="coding-agent-role-permissions"]')).toBeNull();
    expect(host.querySelector('[data-safety-purpose="assistant"]')).toBeNull();
    expect(host.querySelector(`[role="switch"][aria-label="${t("settings-modelconfiguration.reversible_settings_title")}"]`)).toBeNull();
    // Plain-language explanation switch remains available.
    expect(host.querySelector(`[role="switch"][aria-label="${t("approval-action.setting_title")}"]`)).not.toBeNull();

    const radio = (tier: string) =>
      host.querySelector<HTMLInputElement>(`[data-testid="unified-permission-tier-${tier}"] input[type="radio"]`)!;
    expect(radio("default").checked).toBe(true);
    expect(radio("acceptEdits")).not.toBeNull();

    // Switching to Auto accept edits saves immediately with no confirmation modal.
    await act(async () => radio("acceptEdits").click());
    await flush();
    expect(document.body.querySelector("[data-unified-full-access-confirm]")).toBeNull();
    expect(writes.at(-1)).toEqual({ manager: "assistant", body: { permission_tier: "acceptEdits" } });
    expect(radio("acceptEdits").checked).toBe(true);

    // Switching to Auto saves immediately with no confirmation modal.
    await act(async () => radio("auto").click());
    await flush();
    expect(document.body.querySelector("[data-unified-full-access-confirm]")).toBeNull();
    expect(writes.at(-1)).toEqual({ manager: "assistant", body: { permission_tier: "auto" } });
    expect(radio("auto").checked).toBe(true);

    // Selecting Full access opens confirmation dialog first without writing yet.
    const writesBeforeFull = writes.length;
    await act(async () => radio("bypassPermissions").click());
    await flush();
    expect(document.body.querySelector("[data-unified-full-access-confirm]")).not.toBeNull();
    expect(writes).toHaveLength(writesBeforeFull);

    // Confirming Full access sends confirm_autonomous: true.
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="unified-full-access-confirm-submit"]')!.click();
    });
    await flush();
    expect(document.body.querySelector("[data-unified-full-access-confirm]")).toBeNull();
    expect(writes.at(-1)).toEqual({
      manager: "assistant",
      body: { permission_tier: "bypassPermissions", confirm_autonomous: true },
    });
    expect(radio("bypassPermissions").checked).toBe(true);

    // Downgrading back to default requires no confirmation modal.
    await act(async () => radio("default").click());
    await flush();
    expect(document.body.querySelector("[data-unified-full-access-confirm]")).toBeNull();
    expect(writes.at(-1)).toEqual({ manager: "assistant", body: { permission_tier: "default" } });
    expect(radio("default").checked).toBe(true);
  });

  it("renders unified control on unpersisted fresh install and lets the owner explicitly apply default", async () => {
    let persisted = false;
    Object.assign(getState(), {
      features: ["model_roles"],
      assistant: { manager: "assistant", collaboration_roles: true },
    });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/model-config") {
        return json({
          ...(persisted ? { permission_tier: currentTier } : {}),
          default_permission_mode: persisted ? currentTier : "",
          providers: [{ id: "launcher.claude", name: "Claude", kind: "launcher", agent: "claude" }],
          purposes: [],
        });
      }
      if (path === "/api/v1/assistant") {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as Record<string, unknown>;
          writes.push({ manager: new Headers(init.headers).get(MANAGER_HEADER), body });
          if (typeof body.permission_tier === "string") {
            currentTier = body.permission_tier;
            persisted = true;
          }
        }
        return json({
          manager: "assistant",
          permission_tier: currentTier,
          permission_tier_explicit: persisted,
          default_permission_mode: persisted ? currentTier : "",
          orchestration_policy: "guided",
          approval_plain_explain: false,
        });
      }
      throw new Error(`Unexpected request: ${path}`);
    }));

    await act(async () => root.render(<SafetyApprovalsSettings manager="assistant" />));
    await flush();

    expect(host.querySelector('[data-testid="unified-permission-tier"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="safety-global-default-select"]')).toBeNull();
    // Unpersisted banner is visible and allows saving the pre-highlighted default tier explicitly.
    expect(host.querySelector('[data-testid="unified-permission-tier-unpersisted"]')).not.toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="unified-permission-tier-apply-default"]')!.click();
    });
    await flush();
    expect(writes).toEqual([{ manager: "assistant", body: { permission_tier: "default" } }]);
    expect(host.querySelector('[data-testid="unified-permission-tier-unpersisted"]')).toBeNull();
  });

  it("hides acceptEdits when talking to an older three-tier manager that omits permission_tiers", async () => {
    Object.assign(getState(), {
      features: ["model_roles"],
      assistant: { manager: "assistant", collaboration_roles: true, permission_tier: "auto" },
    });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/model-config") {
        return json({
          permission_tier: "auto",
          default_permission_mode: "auto",
          providers: [{ id: "launcher.claude", name: "Claude", kind: "launcher", agent: "claude" }],
          purposes: [],
        });
      }
      if (path === "/api/v1/assistant") {
        return json({
          manager: "assistant",
          permission_tier: "auto",
          default_permission_mode: "auto",
          orchestration_policy: "guided",
          approval_plain_explain: false,
        });
      }
      throw new Error(`Unexpected request: ${path}`);
    }));

    await act(async () => root.render(<SafetyApprovalsSettings manager="assistant" />));
    await flush();

    expect(host.querySelector('[data-testid="unified-permission-tier-default"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="unified-permission-tier-acceptEdits"]')).toBeNull();
    expect(host.querySelector('[data-testid="unified-permission-tier-auto"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="unified-permission-tier-bypassPermissions"]')).not.toBeNull();
  });

  it("keeps acceptEdits selectable on intermediate four-tier managers that emit permission_tier_explicit without permission_tiers", async () => {
    Object.assign(getState(), {
      features: ["model_roles"],
      assistant: {
        manager: "assistant",
        collaboration_roles: true,
        permission_tier: "acceptEdits",
        permission_tier_explicit: true,
      },
    });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/model-config") {
        return json({
          permission_tier: "acceptEdits",
          default_permission_mode: "acceptEdits",
          providers: [{ id: "launcher.claude", name: "Claude", kind: "launcher", agent: "claude" }],
          purposes: [],
        });
      }
      if (path === "/api/v1/assistant") {
        return json({
          manager: "assistant",
          permission_tier: "acceptEdits",
          permission_tier_explicit: true,
          default_permission_mode: "acceptEdits",
          orchestration_policy: "guided",
          approval_plain_explain: false,
        });
      }
      throw new Error(`Unexpected request: ${path}`);
    }));

    await act(async () => root.render(<SafetyApprovalsSettings manager="assistant" />));
    await flush();

    const editsRadio = host.querySelector<HTMLInputElement>('[data-testid="unified-permission-tier-acceptEdits"] input[type="radio"]');
    expect(editsRadio).not.toBeNull();
    expect(editsRadio!.checked).toBe(true);
  });
});
