import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  TASKS_DIRECTION_OKR,
  TASKS_DIRECTION_OKR_COLLECTION,
  TASKS_DIRECTION_OKR_REGION,
  projectTasksDirectionOkr,
  tasksDirectionOkrPlacementBinding,
} from "./tasks-direction-okr-placements";

function makeSnapshot(
  okrVisibility: UIPlacementVisibility | undefined,
  collectionVisibility: UIPlacementVisibility | undefined,
  scope = "web:regular",
): PublicPlacements {
  const entries = [];
  if (okrVisibility) {
    entries.push({ id: uIPlacementID(TASKS_DIRECTION_OKR), visibility: okrVisibility, binding: { hosts: ["web"] } });
  }
  if (collectionVisibility) {
    entries.push({
      id: uIPlacementID(TASKS_DIRECTION_OKR_COLLECTION),
      visibility: collectionVisibility,
      binding: { hosts: ["web"] },
    });
  }
  const bucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(TASKS_DIRECTION_OKR_REGION),
    entries,
  };
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("m1") },
      revision: uIPlacementRevision("rev-1"),
      baseline: [bucket],
      overrides: [],
    },
    recommendation: { digest: "d1", baseline: [bucket] },
    effective: [bucket],
  };
}

describe("tasks-direction-okr-placements", () => {
  it("defaults to shown (pinned) when placements are absent or hub does not publish the entry", () => {
    expect(tasksDirectionOkrPlacementBinding.entries[TASKS_DIRECTION_OKR].defaultVisibility).toBe("pinned");
    expect(projectTasksDirectionOkr(undefined, "regular")).toEqual({ shown: true, collectionShown: false });
    expect(projectTasksDirectionOkr(undefined, "compact")).toEqual({ shown: true, collectionShown: false });
  });

  it("keeps the manual collection action hidden by default even when the board is shown", () => {
    expect(
      tasksDirectionOkrPlacementBinding.entries[TASKS_DIRECTION_OKR_COLLECTION].defaultVisibility,
    ).toBe("hidden");
    expect(projectTasksDirectionOkr(makeSnapshot("pinned", undefined), "regular")).toEqual({
      shown: true,
      collectionShown: false,
    });
  });

  it("hides the OKR section when overridden to hidden in Interface Layout", () => {
    expect(projectTasksDirectionOkr(makeSnapshot("hidden", "pinned"), "regular")).toEqual({
      shown: false,
      collectionShown: true,
    });
    expect(projectTasksDirectionOkr(makeSnapshot("hidden", "pinned", "web:compact"), "compact")).toEqual({
      shown: false,
      collectionShown: true,
    });
    expect(projectTasksDirectionOkr(makeSnapshot("pinned", "hidden"), "regular")).toEqual({
      shown: true,
      collectionShown: false,
    });
  });

  it("shows the collection action only when explicitly enabled", () => {
    expect(projectTasksDirectionOkr(makeSnapshot(undefined, "pinned"), "regular")).toEqual({
      shown: true,
      collectionShown: true,
    });
    expect(projectTasksDirectionOkr(makeSnapshot(undefined, "more", "web:compact"), "compact")).toEqual({
      shown: true,
      collectionShown: true,
    });
    expect(projectTasksDirectionOkr(makeSnapshot(undefined, "hidden"), "regular")).toEqual({
      shown: true,
      collectionShown: false,
    });
  });
});
