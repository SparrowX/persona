// A Claude Code model_refusal_* record (#2528), loaded only when such a record is in the transcript. Keeping this
// notice and its words outside the eagerly loaded Lines module keeps rare recovery UI off the first screen.
import { refusalFacts } from "../../lib/model-fallback";
import { whenExact } from "../../lib/format";
import { isUserInput } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import { useChatActions } from "./chat-actions";
import { ModelChangeDivider } from "./ModelChangeDivider";

/** A refusal in the chat, said once and quietly in every chat (#23233; a terminal session too, #24276): no card, the
 * chat's model divider with the reason ("Opus 5.5 → Opus 5 · ⚠ Refused"), and only where the exchange's own divider
 * does not say the switch already (Lines skips it then). The record itself (category, explanation, the refusal's
 * words) is the fallback card's Original over the composer while the fallback lasts. A refusal without a switch is the
 * same quiet line. */
export function RefusalNotice({ item }: { item: Item }) {
  const r = item.model_refusal!;
  const f = refusalFacts(r);
  if (r.subtype === "model_refusal_fallback" && f.fallback) return <ModelChangeDivider from={f.original} to={f.fallback} refusal={{ category: f.category }} />;
  return (
    <div role="separator" aria-label={t("chat-refusal.plain_refused")} title={whenExact(item.ts)} data-testid="refusal-notice" className="flex min-w-0 items-center gap-2.5 py-2 text-submeta text-orange select-none">
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
      <span aria-hidden className="flex min-w-0 items-center gap-1.5">
        <Icon name="warning" size={12} className="shrink-0" />
        <span className="min-w-0 truncate">{t("chat-refusal.plain_refused")}</span>
      </span>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
    </div>
  );
}

// The way out of a refused turn. What was refused stays in the conversation, so every later turn is refused too until it goes back to
// before the cause: this recovers it, and the confirmation leads further back when the cause is an earlier turn.

/** The item "Rewind to before this turn" names under a refusal: the refusal's own, else (the error is known from the session only)
 *  what started the last turn. */
function refusedTurnItem(errorId: string | undefined, items: readonly Item[]): string | undefined {
  if (items.some((it) => it.id === errorId)) return errorId;
  return items.findLast((it) => (isUserInput(it) || it.wake) && !it.queued && !it.withdrawn)?.id;
}

export interface RefusedTurn {
  itemId?: string;
  /** The error over the composer stands outside the messages' context: the chat's items, since that error may be known from the
   *  session only and name no line of them, and the chat's way to the confirmation. */
  items?: readonly Item[];
  open?: (itemId: string) => void;
}

export function RefusedTurnRecovery({ itemId: named, items, open: given }: RefusedTurn) {
  const inChat = useChatActions()?.rewind?.open;
  const open = given ?? inChat;
  const itemId = items ? refusedTurnItem(named, items) : named;
  if (!open || !itemId?.includes("#") || itemId.startsWith("err-turn:")) return null;
  const recover = () => open(itemId);
  return <Button size="sm" icon="undo" className="touch-hit" testId="rewind-refused" onClick={recover}>{t("chat-rewind-list.refused_action")}</Button>;
}
