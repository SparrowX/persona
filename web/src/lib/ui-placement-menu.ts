import { recordPlacementUse, type UIPlacementUsageSurface } from "./ui-placement-activation";
import type { UIPlacementFormFactor } from "./ui-placements-projection";

export function placementAction<A extends unknown[], R>(
  form: UIPlacementFormFactor | undefined, region: string, id: string, surface: UIPlacementUsageSurface, run: (...args: A) => R,
) {
  return (...args: A) => { recordPlacementUse(form, region, id, surface); return run(...args); };
}

interface MenuActionLike {
  key: string;
  onSelect: () => unknown;
  children?: readonly MenuActionLike[] | (() => Promise<MenuActionLike[]>);
  rename?: { value: string; placeholder?: string; commit: (name: string) => unknown };
}

/**
 * Wrap a MenuItem so accepted leaf activations, inline rename commits, and submenu choices count once,
 * while opening a submenu or cancelling rename/confirm never counts.
 */
export function placementMenuItem<T extends MenuActionLike>(
  form: UIPlacementFormFactor | undefined, region: string, id: string, surface: UIPlacementUsageSurface, item: T,
  childId?: (key: string) => string | undefined,
): T {
  const wrap = (list: readonly MenuActionLike[]) => list.map((c) => {
    const cid = childId ? childId(c.key) : id;
    return cid ? placementMenuItem(form, region, cid, surface, c, childId) : c;
  });
  const next = { ...item };
  if (next.children) {
    const ch = next.children;
    next.children = typeof ch === "function" ? () => ch().then(wrap) : wrap(ch);
    return next;
  }
  if (next.rename) {
    next.rename = { ...next.rename, commit: placementAction(form, region, id, surface, next.rename.commit) };
    return next;
  }
  next.onSelect = placementAction(form, region, id, surface, next.onSelect);
  return next;
}
