// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { connectUsage } from "../../lib/ui-placement-usage";
import type { UIPlacementUsagePolicy } from "../../lib/ui-placement-usage-wire";
import { uIPlacementManagerID, type UIPlacementOwnerRef } from "../../lib/ui-placements-wire";
import { PlacementUsageRows } from "./PlacementUsageRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SHARED_OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-a",
  manager_id: uIPlacementManagerID("mgr-main"),
};

const PRIVATE_OWNER: UIPlacementOwnerRef = {
  kind: "assistant_private",
  hub_scope: "hub-a",
  manager_id: uIPlacementManagerID("mgr-main"),
};

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  localStorage.clear();
  setPairedToken("settings-token");
  await initI18n("en");
  connectUsage();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  connectUsage();
  vi.unstubAllGlobals();
});

describe("PlacementUsageRows", () => {
  it("renders shared and private rows, toggles off, confirms clear while disabled, and shows cleared status", async () => {
    let sharedPolicy: UIPlacementUsagePolicy = { owner: SHARED_OWNER, enabled: true, generation: 1 };
    let privatePolicy: UIPlacementUsagePolicy = { owner: PRIVATE_OWNER, enabled: true, generation: 1 };
    const mutations: Array<{ method: string; path: string; body: UIPlacementUsagePolicy }> = [];

    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const { pathname } = new URL(url, window.location.origin);
      const method = init?.method ?? "GET";
      if (pathname === "/api/v1/navigation/placements/usage") {
        if (method === "GET") return Promise.resolve(jsonResponse(sharedPolicy));
        const body = JSON.parse(String(init?.body)) as UIPlacementUsagePolicy;
        mutations.push({ method, path: pathname, body });
        if (method === "PATCH") {
          sharedPolicy = { ...sharedPolicy, enabled: body.enabled, generation: sharedPolicy.generation + 1 };
          return Promise.resolve(jsonResponse(sharedPolicy));
        }
        if (method === "DELETE") {
          sharedPolicy = { ...sharedPolicy, generation: sharedPolicy.generation + 1 };
          return Promise.resolve(jsonResponse(sharedPolicy));
        }
      }
      if (pathname === "/api/v1/managers/mgr-main/navigation/placements/usage") {
        if (method === "GET") return Promise.resolve(jsonResponse(privatePolicy));
        const body = JSON.parse(String(init?.body)) as UIPlacementUsagePolicy;
        mutations.push({ method, path: pathname, body });
        if (method === "PATCH") {
          privatePolicy = { ...privatePolicy, enabled: body.enabled, generation: privatePolicy.generation + 1 };
          return Promise.resolve(jsonResponse(privatePolicy));
        }
        if (method === "DELETE") {
          privatePolicy = { ...privatePolicy, generation: privatePolicy.generation + 1 };
          return Promise.resolve(jsonResponse(privatePolicy));
        }
      }
      return Promise.resolve(jsonResponse({}, 404));
    }));

    act(() => {
      root.render(<PlacementUsageRows />);
    });
    act(() => {
      connectUsage(SHARED_OWNER, PRIVATE_OWNER);
    });

    await vi.waitFor(() => {
      const switches = host.querySelectorAll('button[role="switch"]');
      expect(switches).toHaveLength(2);
    });

    const sharedRow = host.querySelector('[data-settings-row="placement-usage-shared"]') as HTMLElement;
    const privateRow = host.querySelector('[data-settings-row="placement-usage-private"]') as HTMLElement;
    expect(sharedRow).not.toBeNull();
    expect(privateRow).not.toBeNull();

    const sharedSwitch = sharedRow.querySelector('button[role="switch"]') as HTMLButtonElement;
    expect(sharedSwitch.getAttribute("aria-checked")).toBe("true");

    // Disable shared usage tracking.
    await act(async () => {
      sharedSwitch.click();
    });
    await vi.waitFor(() => {
      expect(sharedRow.querySelector('button[role="switch"]')?.getAttribute("aria-checked")).toBe("false");
    });

    // Click Clear -> opens inline confirmation -> Cancel must NOT call DELETE.
    const clearButton = [...sharedRow.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Clear counts")!;
    await act(async () => {
      clearButton.click();
    });
    const cancelButton = [...sharedRow.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Cancel")!;
    expect(cancelButton).toBeDefined();
    await act(async () => {
      cancelButton.click();
    });
    expect(mutations.filter((m) => m.method === "DELETE")).toHaveLength(0);

    // Re-open Clear while disabled and confirm -> DELETE sent with generation 2, Cleared status appears for generation 3.
    const clearButtonAgain = [...sharedRow.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Clear counts")!;
    await act(async () => {
      clearButtonAgain.click();
    });
    const confirmButton = [...sharedRow.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Clear all counts")!;
    await act(async () => {
      confirmButton.click();
    });

    await vi.waitFor(() => {
      const status = sharedRow.querySelector('[role="status"]');
      expect(status?.textContent?.trim()).toBe("Cleared");
    });
    expect(mutations.some((m) => m.method === "DELETE" && m.body.generation === 2 && m.body.enabled === false)).toBe(true);

    // Re-enabling clears the "Cleared" status indicator.
    await act(async () => {
      (sharedRow.querySelector('button[role="switch"]') as HTMLButtonElement).click();
    });
    await vi.waitFor(() => {
      expect(sharedRow.querySelector('button[role="switch"]')?.getAttribute("aria-checked")).toBe("true");
      expect(sharedRow.querySelector('[role="status"]')).toBeNull();
    });
  });

  it("shows a recoverable error row when loading policy fails and recovers on Retry", async () => {
    let attempts = 0;
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const { pathname } = new URL(url, window.location.origin);
      if (pathname === "/api/v1/navigation/placements/usage") {
        attempts++;
        if (attempts === 1) return Promise.resolve(jsonResponse({ error: "unavailable" }, 503));
        return Promise.resolve(jsonResponse({ owner: SHARED_OWNER, enabled: true, generation: 1 }));
      }
      return Promise.resolve(jsonResponse({}, 404));
    }));

    act(() => {
      root.render(<PlacementUsageRows />);
    });
    act(() => {
      connectUsage(SHARED_OWNER);
    });

    await vi.waitFor(() => {
      expect(host.textContent).toContain("Could not update counts. Check the current setting.");
    });

    const retry = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Check again")!;
    await act(async () => {
      retry.click();
    });

    await vi.waitFor(() => {
      expect(host.querySelector('[data-settings-row="placement-usage-shared"]')).not.toBeNull();
      expect(host.querySelector('button[role="switch"]')?.getAttribute("aria-checked")).toBe("true");
    });
  });
});
