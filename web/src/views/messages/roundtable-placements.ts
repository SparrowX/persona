// Projection for the owner's roundtable actions (#18605) in `core/messages.workspace-toolbar`. The Go catalog ships them
// hidden in every scope, so an upgrade shows nothing new: the owner places them in Settings → Interface layout.
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import type { MessagesWorkspaceToolbarEntryID, ProjectedMessagesWorkspaceToolbar } from "./messages-workspace-placements";

export const MESSAGES_COLLABORATION_NEXT_ROUND =
  "core/messages.collaboration-next-round" satisfies MessagesWorkspaceToolbarEntryID;
export const MESSAGES_COLLABORATION_CHAIR_ADVICE =
  "core/messages.collaboration-chair-advice" satisfies MessagesWorkspaceToolbarEntryID;
export const MESSAGES_COLLABORATION_RESULT_LINKS =
  "core/messages.collaboration-result-links" satisfies MessagesWorkspaceToolbarEntryID;

export const roundtablePlacementBinding = {
  region: "core/messages.workspace-toolbar",
  entries: {
    [MESSAGES_COLLABORATION_NEXT_ROUND]: { defaultVisibility: "hidden" },
    [MESSAGES_COLLABORATION_CHAIR_ADVICE]: { defaultVisibility: "hidden" },
    [MESSAGES_COLLABORATION_RESULT_LINKS]: { defaultVisibility: "hidden" },
  },
} as const;

export interface ProjectedRoundtable {
  nextRound: boolean;
  advice: boolean;
  links: boolean;
}

/** Reads the toolbar projection the thread already resolved; an unadopted or older layout keeps them hidden. */
export function projectRoundtable(toolbar: Pick<ProjectedMessagesWorkspaceToolbar, "visibility">): ProjectedRoundtable {
  const vis = new Map<string, UIPlacementVisibility>([
    [MESSAGES_COLLABORATION_NEXT_ROUND, toolbar.visibility[MESSAGES_COLLABORATION_NEXT_ROUND] ?? "hidden"],
    [MESSAGES_COLLABORATION_CHAIR_ADVICE, toolbar.visibility[MESSAGES_COLLABORATION_CHAIR_ADVICE] ?? "hidden"],
    [MESSAGES_COLLABORATION_RESULT_LINKS, toolbar.visibility[MESSAGES_COLLABORATION_RESULT_LINKS] ?? "hidden"],
  ]);
  return {
    nextRound: vis.get(MESSAGES_COLLABORATION_NEXT_ROUND) !== "hidden",
    advice: vis.get(MESSAGES_COLLABORATION_CHAIR_ADVICE) !== "hidden",
    links: vis.get(MESSAGES_COLLABORATION_RESULT_LINKS) !== "hidden",
  };
}
