// Pure projection for per-conversation auto-compact window controls in SessionInsightsPopover (#41052).
// Aligns with server/internal/assistant/uiplacements/uiplacementshttp/recommendation_chat.go.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const COMPACT_WINDOW_REGION = "core/conversation.compact-window" satisfies WebUIPlacementRegionID;

export const COMPACT_WINDOW_OVERRIDE = "core/conversation.compact-window-override" satisfies WebUIPlacementEntryID;
export const COMPACT_WINDOW_APPLY_GLOBAL = "core/conversation.compact-window-apply-global" satisfies WebUIPlacementEntryID;

export const compactWindowPlacementBinding = {
  region: COMPACT_WINDOW_REGION,
  entries: {
    [COMPACT_WINDOW_OVERRIDE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [COMPACT_WINDOW_APPLY_GLOBAL]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedCompactWindow {
  override: boolean;
  applyGlobal: boolean;
}

/** Resolve per-conversation compact-window control visibility for the active Web form factor. */
export function projectCompactWindow(placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor): ProjectedCompactWindow {
  if (!placements) return { override: false, applyGlobal: false };
  const bucket = projectUIPlacements(placements.layout, placements.recommendation, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === COMPACT_WINDOW_REGION);
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visibility.set(entry.id, entry.visibility);
  }
  return {
    override: (visibility.get(COMPACT_WINDOW_OVERRIDE) ?? "hidden") !== "hidden",
    applyGlobal: (visibility.get(COMPACT_WINDOW_APPLY_GLOBAL) ?? "hidden") !== "hidden",
  };
}
