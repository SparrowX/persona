import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectTaskStory, TASK_STORY_CLAIM_LINK, TASK_STORY_PLACEMENT_IDS } from "./task-story-placements";
import { visibleTaskStoryPlacements } from "./task-story-placements.test-fixture";

describe("Task Story placement projection", () => {
  it("is hidden on cold start, including missing buckets and entries", () => {
    for (const projected of [projectTaskStory(undefined, "regular"), projectTaskStory(undefined, "compact")]) {
      expect(Object.values(projected).every((visible) => visible === false)).toBe(true);
    }
  });

  it("uses the real effective buckets for regular and compact overrides", () => {
    for (const formFactor of ["regular", "compact"] as const) {
      const projected = projectTaskStory(visibleTaskStoryPlacements, formFactor);
      expect(Object.values(projected).every((visible) => visible === true)).toBe(true);
    }
  });

  it("does not widen one visible entry into sibling controls", () => {
    const onlyClaim = {
      effective: visibleTaskStoryPlacements.effective!.map((bucket) => ({
        ...bucket,
        entries: bucket.entries?.filter((entry) => entry.id === TASK_STORY_CLAIM_LINK),
      })),
    } as PublicPlacements;
    const projected = projectTaskStory(onlyClaim, "regular");
    expect(projected.showClaimLink).toBe(true);
    expect(projected.showLatestClaim).toBe(false);
    expect(Object.values(projected).filter(Boolean)).toHaveLength(1);
    expect(TASK_STORY_PLACEMENT_IDS).toHaveLength(14);
  });
});
