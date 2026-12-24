import type { PublicPlacements } from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementRegionID, uIPlacementScope, type UIPlacementBucket } from "../../lib/ui-placements-wire";
import { TASK_STORY_PLACEMENT_IDS, TASK_STORY_REGION } from "./task-story-placements";

/** Real projection input with every Story control enabled, shared by component tests without changing other placements. */
export const visibleTaskStoryPlacements = {
  effective: ["web:regular", "web:compact"].map((scope): UIPlacementBucket => ({
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(TASK_STORY_REGION),
    entries: TASK_STORY_PLACEMENT_IDS.map((id) => ({
      id: uIPlacementID(id),
      visibility: "pinned" as const,
      binding: { hosts: ["web"] },
    })),
  })),
} as unknown as PublicPlacements;
