import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const COMPOSER_STATUS_BAR_REGION = "core/composer.status-bar" satisfies WebUIPlacementRegionID;

export const COMPOSER_STATUS_SOURCE = "core/composer.status-source" satisfies WebUIPlacementEntryID;
export const COMPOSER_STATUS_WORKSPACE = "core/composer.status-workspace" satisfies WebUIPlacementEntryID;
export const COMPOSER_STATUS_QUOTA = "core/composer.status-quota" satisfies WebUIPlacementEntryID;

export const composerStatusBarPlacementBinding = {
  region: COMPOSER_STATUS_BAR_REGION,
  entries: {
    [COMPOSER_STATUS_SOURCE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [COMPOSER_STATUS_WORKSPACE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [COMPOSER_STATUS_QUOTA]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type ComposerStatusBarEntryID = keyof typeof composerStatusBarPlacementBinding.entries;
