import type { UIPlacementFormFactor } from "./ui-placements-projection";

export type UIPlacementUsageSurface = "direct" | "overflow";
type Count = (form: UIPlacementFormFactor | undefined, region: string, id: string, surface: UIPlacementUsageSurface) => void;
let count: Count | undefined;

export function installPlacementCounter(next: Count | undefined) { count = next; }

export function recordPlacementUse(
  form: UIPlacementFormFactor | undefined, region: string, id: string, surface: UIPlacementUsageSurface = "direct",
) {
  try { count?.(form, region, id, surface); } catch { /* never change host action outcome */ }
}

export function countUse(id: string, overflow?: boolean, form?: UIPlacementFormFactor) {
  recordPlacementUse(form, "", id, overflow ? "overflow" : "direct");
}

export function withUse<A extends unknown[], R>(
  id: string, run: (...args: A) => R, overflow?: boolean, form?: UIPlacementFormFactor,
) {
  return (...args: A) => { countUse(id, overflow, form); return run(...args); };
}

export function wrapUseItem<T extends { onSelect: () => unknown; children?: unknown }>(
  id: string, item: T, overflow?: boolean, form?: UIPlacementFormFactor,
): T {
  const next = { ...item };
  if (Array.isArray(next.children)) next.children = next.children.map((c) => wrapUseItem(id, c as T, overflow, form));
  else next.onSelect = withUse(id, next.onSelect, overflow, form);
  return next;
}
