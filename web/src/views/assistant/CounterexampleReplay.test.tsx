// @vitest-environment jsdom
import { readdirSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import type { PlanPermissionPreview, TaskPermissionPreview, TaskPlan } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";
import { deserializeCounterexample, type MbtCounterexample } from "../../test/mbt-engine";

const { previewPlanPermissions, startPlan } = vi.hoisted(() => ({ previewPlanPermissions: vi.fn(), startPlan: vi.fn() }));
vi.mock("../../lib/feed-actions", async (original) => ({
  ...(await original<typeof import("../../lib/feed-actions")>()),
  previewPlanPermissions,
  startPlan,
}));

const { PlanCard } = await import("./Tasks");
beforeAll(() => loadPages(), 60_000);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface PreviewRow {
  requested: string;
  effective: string;
  source: string;
  reason: string;
  unverified_cause?: string;
  owner_confirmable?: boolean;
  revision: string;
  allowed_modes: string[];
  machine: string;
  workspace: string;
  launcher: string;
  host: string;
  agent: string;
}

type PlanPermissionStep =
  | { kind: "preview"; rows: PreviewRow[]; ready_count: number; blocked_count: number }
  | { kind: "confirm"; index: number }
  | { kind: "server_refresh"; rows: PreviewRow[]; ready_count: number; blocked_count: number }
  | { kind: "start" };

type PlanPermissionFixture = MbtCounterexample<PlanPermissionStep>;

const FIXTURE_DIR = resolve(import.meta.dirname, "../../../../spec/fixtures/counterexamples");

function loadFixtures(): { file: string; fixture: PlanPermissionFixture }[] {
  return readdirSync(FIXTURE_DIR)
    .filter((name) => name.endsWith(".json"))
    .sort()
    .map((file) => ({
      file,
      fixture: deserializeCounterexample<PlanPermissionStep>(readFileSync(resolve(FIXTURE_DIR, file), "utf8")),
    }))
    .filter(({ fixture }) => fixture.domain === "plan-permissions");
}

const fixtures = loadFixtures();

function previewOf(step: { rows: PreviewRow[]; ready_count: number; blocked_count: number }): PlanPermissionPreview {
  return {
    permissions: step.rows as unknown as TaskPermissionPreview[],
    ready_count: step.ready_count,
    blocked_count: step.blocked_count,
  };
}

let root: Root;
let host: HTMLDivElement;
const before = { features: getState().features, machines: getState().machines };

beforeEach(() => {
  previewPlanPermissions.mockReset();
  startPlan.mockReset();
  Object.assign(getState(), {
    features: ["permissions.task-plan-preview"],
    machines: [{ id: "mac", name: "Mac" }, { id: "linux", name: "Linux" }],
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), before);
});

describe("spec/fixtures/counterexamples replayed through the Web plan card", () => {
  for (const { file, fixture } of fixtures) {
    it(`${file}: drops a stale owner confirmation after the server preview changes`, async () => {
      const previewStep = fixture.minimized_steps.find((step) => step.kind === "preview")!;
      const confirmStep = fixture.minimized_steps.find((step) => step.kind === "confirm")!;
      const refreshStep = fixture.minimized_steps.find((step) => step.kind === "server_refresh")!;
      const startStep = fixture.minimized_steps.find((step) => step.kind === "start")!;
      expect(previewStep.kind).toBe("preview");
      expect(confirmStep.kind).toBe("confirm");
      expect(refreshStep.kind).toBe("server_refresh");
      expect(startStep.kind).toBe("start");

      const initialPreview = previewOf(previewStep);
      const refreshedPreview = previewOf(refreshStep);
      const initialRow = previewStep.rows[confirmStep.index]!;
      const refreshedRow = refreshStep.rows[confirmStep.index]!;
      const plan: TaskPlan = {
        id: "plan",
        conversation: "conversation",
        state: "open",
        tasks: [{ title: "Update cache", prompt: "Update cache", machine: initialRow.machine, cwd: initialRow.workspace }],
      };

      previewPlanPermissions.mockResolvedValueOnce(initialPreview).mockResolvedValue(refreshedPreview);
      startPlan
        .mockRejectedValueOnce(new ApiError(409, "changed", { code: "permission_preview_changed" }))
        .mockResolvedValue({ ...plan, state: "started" });

      // Step 1: preview. The owner sees the unverified, owner-confirmable row at rev-1.
      await act(async () => root.render(<PlanCard plan={plan} />));
      await vi.waitFor(() => expect(previewPlanPermissions).toHaveBeenCalledTimes(1));
      await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirm]")).not.toBeNull());
      expect(host.querySelector("[data-plan-permission-confirmed]")).toBeNull();
      expect(host.querySelector("[data-plan-permission-blocked]")).not.toBeNull();

      // Step 2: confirm. A one-task plan starts at once on the confirmation; the request carries the displayed preview
      // and the confirmed row index. The server rejects it because its fresh preview changed.
      await act(async () => {
        host.querySelector<HTMLButtonElement>("[data-plan-permission-confirm]")!.click();
      });
      await vi.waitFor(() => expect(startPlan).toHaveBeenCalledTimes(1));
      expect(startPlan.mock.calls[0]![0]).toBe(plan);
      expect(startPlan.mock.calls[0]![1]).toBe(false);
      expect(startPlan.mock.calls[0]![2]).toBeUndefined();
      expect(startPlan.mock.calls[0]![3]).toBe(false);
      expect(startPlan.mock.calls[0]![4]).toEqual({
        permissions: initialPreview.permissions,
        startReadyOnly: false,
        confirmUnverified: [confirmStep.index],
      });
      await vi.waitFor(() => expect(previewPlanPermissions).toHaveBeenCalledTimes(2));

      // Step 3: server_refresh. The card rechecked the fresh preview and dropped the stale confirmation; it never
      // issues a second start by itself.
      await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirmed]")).toBeNull());
      await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-summary]")).not.toBeNull());
      expect(startPlan).toHaveBeenCalledTimes(1);
      if (refreshedRow.owner_confirmable && refreshedRow.requested) {
        await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirm]")).not.toBeNull());
      } else {
        expect(host.querySelector("[data-plan-permission-confirm]")).toBeNull();
        await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-blocked]")).not.toBeNull());
      }

      // Step 4: start. These fixtures contain only the blocked row (ready_count === 0), so after the recheck the card
      // renders no Start button at all: there is nothing to click and no stale request can be sent.
      expect(refreshedPreview.ready_count).toBe(0);
      expect(host.querySelector<HTMLButtonElement>('[data-testid="plan-primary"]')).toBeNull();
      expect(startPlan).toHaveBeenCalledTimes(1);
      expect(previewPlanPermissions).toHaveBeenCalledTimes(2);
      expect(host.querySelector("[data-plan-permission-confirmed]")).toBeNull();
    });
  }

  it("re-renders Start with a ready row after the recheck and starts ready-only without the stale confirmation index", async () => {
    const readyRow: PreviewRow = {
      requested: "default",
      effective: "default",
      source: "agent",
      reason: "",
      revision: "ready-1",
      allowed_modes: ["default"],
      machine: "mac",
      workspace: "/project/a",
      launcher: "claude",
      host: "herdr",
      agent: "claude",
    };
    const unverifiedRow: PreviewRow = {
      requested: "bypassPermissions",
      effective: "",
      source: "launcher",
      reason: "unverified",
      unverified_cause: "agent_unknown",
      owner_confirmable: true,
      revision: "rev-1",
      allowed_modes: [],
      machine: "linux",
      workspace: "/project/b",
      launcher: "cc-wrap",
      host: "herdr",
      agent: "claude",
    };
    const initialPreview: PlanPermissionPreview = {
      permissions: [readyRow, unverifiedRow] as unknown as TaskPermissionPreview[],
      ready_count: 1,
      blocked_count: 1,
    };
    const refreshedPreview: PlanPermissionPreview = {
      permissions: [readyRow, { ...unverifiedRow, revision: "rev-2" }] as unknown as TaskPermissionPreview[],
      ready_count: 1,
      blocked_count: 1,
    };
    const plan: TaskPlan = {
      id: "plan",
      conversation: "conversation",
      state: "open",
      tasks: [
        { title: "Ready task", prompt: "Ready task", machine: "mac", cwd: "/project/a" },
        { title: "Confirm task", prompt: "Confirm task", machine: "linux", cwd: "/project/b" },
      ],
    };

    previewPlanPermissions.mockResolvedValueOnce(initialPreview).mockResolvedValue(refreshedPreview);
    startPlan
      .mockRejectedValueOnce(new ApiError(409, "changed", { code: "permission_preview_changed" }))
      .mockResolvedValueOnce({ ...plan, state: "started" });

    await act(async () => root.render(<PlanCard plan={plan} />));
    await vi.waitFor(() => expect(previewPlanPermissions).toHaveBeenCalledTimes(1));
    await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirm]")).not.toBeNull());
    expect(host.querySelector("[data-plan-permission-blocked]")).not.toBeNull();

    // Confirm row 1 in a two-row plan: this marks the row without starting yet.
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-plan-permission-confirm]")!.click();
    });
    await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirmed]")).not.toBeNull());
    expect(startPlan).toHaveBeenCalledTimes(0);

    // First Start sends the displayed rev-1 preview and the stale confirmation index [1]; the server rejects it.
    const firstPrimary = host.querySelector<HTMLButtonElement>('[data-testid="plan-primary"]');
    expect(firstPrimary).not.toBeNull();
    await act(async () => {
      firstPrimary!.click();
    });
    await vi.waitFor(() => expect(startPlan).toHaveBeenCalledTimes(1));
    expect(startPlan.mock.calls[0]![4]).toEqual({
      permissions: initialPreview.permissions,
      startReadyOnly: false,
      confirmUnverified: [1],
    });

    // The card rechecks the fresh preview (rev-2), drops the stale confirmation and re-renders Start because row 0
    // is still ready.
    await vi.waitFor(() => expect(previewPlanPermissions).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-summary]")).not.toBeNull());
    await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirmed]")).toBeNull());
    await vi.waitFor(() => expect(host.querySelector("[data-plan-permission-confirm]")).not.toBeNull());
    const secondPrimary = host.querySelector<HTMLButtonElement>('[data-testid="plan-primary"]');
    expect(secondPrimary).not.toBeNull();

    // Clicking the re-rendered Start submits the refreshed preview ready-only and never carries the stale index.
    await act(async () => {
      secondPrimary!.click();
    });
    await vi.waitFor(() => expect(startPlan).toHaveBeenCalledTimes(2));
    expect(startPlan.mock.calls[1]![4]).toEqual({
      permissions: refreshedPreview.permissions,
      startReadyOnly: true,
    });
    expect(startPlan.mock.calls[1]![4]).not.toHaveProperty("confirmUnverified");
    expect(previewPlanPermissions).toHaveBeenCalledTimes(2);
  });
});
