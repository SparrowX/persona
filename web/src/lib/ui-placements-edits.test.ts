import { describe, expect, it } from "vitest";
import { canReplayPlacementEdits, copyUIPlacementRegion } from "./ui-placements-edits";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket, type UIPlacementEntry, type UIPlacementLayout,
} from "./ui-placements-wire";

const region_id = uIPlacementRegionID("core/composer.actions");
const meter = uIPlacementID("core/composer.context-meter");
const model = uIPlacementID("core/composer.model");
const attach = uIPlacementID("core/composer.open-attachments");
const from = uIPlacementScope("web:regular");
const ios = uIPlacementScope("ios:compact");
const entryIDs = [meter, model, attach];

function state() {
  const entries: UIPlacementEntry[] = entryIDs.map((id) => ({
    id, visibility: "pinned", binding: { hosts: id === meter ? ["web"] : ["web", "ios"] },
  }));
  const bucket: UIPlacementBucket = { region_id, scope: uIPlacementScope("global"), entries };
  const layout: UIPlacementLayout = {
    owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") },
    revision: uIPlacementRevision("first"), baseline: [bucket],
    overrides: [{ region_id, scope: from, order: [attach, meter, model],
      entries: [{ id: meter, visibility: "hidden" }, { id: model, visibility: "more" }] }],
  };
  return { layout, recommendation: { digest: "current", baseline: [bucket] } };
}

describe("copying effective host bindings", () => {
  it("uses negotiated order for copy and refuses to replay across a changed interleaving", () => {
    const source = state();
    const to = uIPlacementScope("web:compact");
    const baseline = source.layout.baseline[0];
    const entries = baseline.entries!.toReversed();
    const original = { ...source, effective: [{ ...baseline, scope: from }, { ...baseline, scope: to }] };
    const reordered = { ...source, effective: [{ ...baseline, scope: from, entries }, { ...baseline, scope: to }] };
    expect(copyUIPlacementRegion(original, { region_id, from, to, entryIDs }).operations).toEqual([]);
    expect(copyUIPlacementRegion(reordered, { region_id, from, to, entryIDs }).operations).toContainEqual(
      expect.objectContaining({ op: "move_before" }),
    );
    expect(canReplayPlacementEdits(original, reordered, [
      { op: "move_before", target: { region_id, scope: from, id: model }, before_id: meter },
    ])).toBe(false);
  });

  it("excludes Web-only entries from visibility, moves and anchors on iOS", () => {
    expect(copyUIPlacementRegion(state(), { region_id, from, to: ios, entryIDs }).operations).toEqual([
      { op: "set_visibility", target: { region_id, id: model }, visibility: "more" },
      { op: "move_before", target: { region_id, id: attach }, before_id: model },
    ]);
  });

  it.each(["layout", "recommendation"] as const)("honors the exact %s binding for each size", (side) => {
    const snapshot = state();
    snapshot[side].baseline.push({ region_id, scope: ios, entries: [{ id: model, binding: { hosts: ["web"] } }] });
    expect(copyUIPlacementRegion(snapshot, { region_id, from, to: ios, entryIDs }).operations).toEqual([]);
    expect(copyUIPlacementRegion(snapshot, { region_id, from, to: uIPlacementScope("ios:regular"), entryIDs })
      .operations).toHaveLength(2);
  });

  it.each(["global", "regular", "compact"])("copies applicable entries into the shared %s layer", (scope) => {
    const snapshot = state();
    const to = uIPlacementScope(scope);
    const copy = () => copyUIPlacementRegion(snapshot, { region_id, from, to, entryIDs: [meter] }).operations;
    expect(copy()).toEqual([{ op: "set_visibility", target: { region_id, id: meter }, visibility: "hidden" }]);
    snapshot.recommendation.baseline = [{ ...snapshot.recommendation.baseline[0], entries: [
      { id: meter, binding: { hosts: ["ios"] } },
    ] }];
    expect(copy()).toEqual([]);
  });

  it("does not replay a move whose anchor exists but cannot run on the target host", () => {
    const snapshot = state();
    expect(canReplayPlacementEdits(snapshot, snapshot, [
      { op: "move_before", target: { region_id, scope: ios, id: model }, before_id: meter },
    ])).toBe(false);
  });
});
