// Pure projection for `core/message.footer` (#28869 Phase 3-a2).
// Aligns strictly with server/internal/assistant/uiplacements/uiplacementshttp/recommendation.go.
// Falls back to legacy behavior when no snapshot is available or the region has not been adopted yet.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

export type TurnUsageVariant = "summary" | "compact";

export function normalizeTurnUsageVariant(variant?: string): TurnUsageVariant {
  return variant === "compact" ? "compact" : "summary";
}

export const MESSAGE_FOOTER_REGION = uIPlacementRegionID("core/message.footer" satisfies WebUIPlacementRegionID);

export const MESSAGE_FOOTER_ENTRY_IDS = [
  "core/message.copy",
  "core/message.fork",
  "core/message.quote",
  "core/message.translate",
  "core/message.turn-usage",
  "core/message.pin",
  "core/message.forward",
  "core/message.share-image",
  "core/message.star",
  "core/message.save-as-prompt",
  "core/message.edit",
  "core/message.select-text",
  "core/message.scroll-to-top",
  "core/message.use-as-context",
  "core/message.rewind-conversation",
  "core/message.rewind-code",
  "core/message.delete",
] as const satisfies readonly WebUIPlacementEntryID[];

export type MessageFooterEntryID = (typeof MESSAGE_FOOTER_ENTRY_IDS)[number];

export const MESSAGE_FOOTER_DEFAULTS: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>> = {
  "core/message.copy": "pinned",
  "core/message.fork": "pinned",
  "core/message.quote": "pinned",
  "core/message.translate": "pinned",
  "core/message.turn-usage": "pinned",
  "core/message.pin": "more",
  "core/message.forward": "more",
  "core/message.share-image": "more",
  "core/message.star": "more",
  "core/message.save-as-prompt": "more",
  "core/message.edit": "pinned",
  "core/message.select-text": "more",
  "core/message.scroll-to-top": "pinned",
  "core/message.use-as-context": "more",
  "core/message.rewind-conversation": "more",
  "core/message.rewind-code": "more",
  "core/message.delete": "more",
};

export const messageFooterPlacementBinding = {
  region: "core/message.footer" satisfies WebUIPlacementRegionID,
  entries: MESSAGE_FOOTER_DEFAULTS,
} as const;

export interface ResolvedMessageFooterPlacements {
  /** True when `core/message.footer` has live adopted Web placements; false preserves legacy defaults 1:1. */
  live: boolean;
  /** Entry IDs explicitly adopted in the projected Web bucket (absent entries keep bundled pre-Phase-4 defaults). */
  adopted: ReadonlySet<MessageFooterEntryID>;
  visibility: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>>;
  order: readonly MessageFooterEntryID[];
  pinned: readonly MessageFooterEntryID[];
  more: readonly MessageFooterEntryID[];
  turnUsageVariant: TurnUsageVariant;
}

const KNOWN_IDS = new Set<string>(MESSAGE_FOOTER_ENTRY_IDS);
const EMPTY_ADOPTED: ReadonlySet<MessageFooterEntryID> = new Set();

const BUNDLED_FALLBACK: ResolvedMessageFooterPlacements = {
  live: false,
  adopted: EMPTY_ADOPTED,
  visibility: MESSAGE_FOOTER_DEFAULTS,
  order: MESSAGE_FOOTER_ENTRY_IDS,
  pinned: MESSAGE_FOOTER_ENTRY_IDS.filter((id) => MESSAGE_FOOTER_DEFAULTS[id] === "pinned"),
  more: MESSAGE_FOOTER_ENTRY_IDS.filter((id) => MESSAGE_FOOTER_DEFAULTS[id] === "more"),
  turnUsageVariant: "summary",
};

/** Resolve `core/message.footer` for the active Web form factor (`web:regular` / `web:compact`). */
export function resolveMessageFooterPlacements(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ResolvedMessageFooterPlacements {
  if (!placements) return BUNDLED_FALLBACK;
  const bucket = effectiveUIPlacements(
    placements,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === MESSAGE_FOOTER_REGION);
  if (!bucket?.entries?.length) return BUNDLED_FALLBACK;

  const liveById = new Map<MessageFooterEntryID, UIPlacementVisibility>();
  const liveOrder: MessageFooterEntryID[] = [];
  let turnUsageVariant: TurnUsageVariant = "summary";
  for (const entry of bucket.entries) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (!KNOWN_IDS.has(entry.id)) continue;
    const id = entry.id as MessageFooterEntryID;
    if (!liveById.has(id)) liveOrder.push(id);
    liveById.set(id, entry.visibility);
    if (id === "core/message.turn-usage") turnUsageVariant = normalizeTurnUsageVariant(entry.variant);
  }
  if (!liveOrder.length) return BUNDLED_FALLBACK;

  // Preserve projected order for adopted entries while keeping any unadopted entry in its canonical slot.
  const order: MessageFooterEntryID[] = [];
  const emitted = new Set<MessageFooterEntryID>();
  let cursor = 0;
  for (const id of MESSAGE_FOOTER_ENTRY_IDS) {
    if (liveById.has(id)) {
      while (cursor < liveOrder.length) {
        const nextId = liveOrder[cursor++]!;
        if (emitted.has(nextId)) continue;
        order.push(nextId);
        emitted.add(nextId);
        break;
      }
    } else if (!emitted.has(id)) {
      order.push(id);
      emitted.add(id);
    }
  }
  for (const id of MESSAGE_FOOTER_ENTRY_IDS) {
    if (!emitted.has(id)) {
      order.push(id);
      emitted.add(id);
    }
  }

  const visibility = { ...MESSAGE_FOOTER_DEFAULTS };
  for (const [id, vis] of liveById) visibility[id] = vis;

  const adopted = new Set<MessageFooterEntryID>(liveOrder);
  const limit = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const pinned: MessageFooterEntryID[] = [];
  const overflowedPinned: MessageFooterEntryID[] = [];
  const explicitMore: MessageFooterEntryID[] = [];
  let adoptedPinnedCount = 0;

  for (const id of order) {
    const vis = visibility[id];
    if (vis === "pinned") {
      if (!adopted.has(id) || limit === undefined || adoptedPinnedCount < limit) {
        pinned.push(id);
        if (adopted.has(id)) adoptedPinnedCount += 1;
      } else {
        visibility[id] = "more";
        overflowedPinned.push(id);
      }
    } else if (vis === "more") {
      explicitMore.push(id);
    }
  }

  return {
    live: true,
    adopted,
    visibility,
    order,
    pinned,
    more: [...overflowedPinned, ...explicitMore],
    turnUsageVariant,
  };
}
