// Pure projection for "Rewind to here" on messages that have no menu of their own (#40310, Refs #28869).
// Aligns with server/internal/assistant/uiplacements/uiplacementshttp/recommendation_chat.go.
//
// A supervision, relayed or scheduled message is drawn without a message menu, so the shortcut is a new control: hidden in every
// scope until someone turns it on in Interface Layout, and without a feed too. Every such turn can be chosen all the same: "Rewind to
// here" in any message's menu leads to the list of turns.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const REWIND_REGION = "core/conversation.rewind" satisfies WebUIPlacementRegionID;

export const REWIND_TURN = "core/conversation.rewind-turn" satisfies WebUIPlacementEntryID;

export const rewindPlacementBinding = {
  region: REWIND_REGION,
  entries: {
    [REWIND_TURN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedRewind {
  showTurn: boolean;
}

/** Resolve the shortcut's visibility for the active Web form factor. */
export function projectRewind(placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor): ProjectedRewind {
  if (!placements) return { showTurn: false };
  const bucket = projectUIPlacements(placements.layout, placements.recommendation, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === REWIND_REGION);
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visibility.set(entry.id, entry.visibility);
  }
  return {
    showTurn: (visibility.get(REWIND_TURN) ?? "hidden") !== "hidden",
  };
}
