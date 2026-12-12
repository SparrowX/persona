import type { PublicPlacements } from "./ui-placements-client";
import { projectUIPlacements } from "./ui-placements-projection";
import type { UIPlacementScope } from "./ui-placements-wire";

export function effectiveUIPlacements(snapshot: PublicPlacements | undefined, scope: UIPlacementScope) {
  if (!snapshot) return [];
  if (snapshot.effective) {
    const sheet = snapshot.effective.filter((bucket) => bucket.scope === scope);
    if (sheet.length || scope.startsWith("web:") || !scope.includes(":")) return sheet;
  }
  return projectUIPlacements(snapshot.layout, snapshot.recommendation, scope);
}
