// Accepted sends that a Stop cancelled before the model read them. The computer reports the cancellation to the hub's
// receipt a moment after the turn ends, and no push carries it, so a send still drawn as queued asks for its receipt.
import { useCallback, useEffect, useEffectEvent, useRef, useState } from "react";
import { credentialOwner, getToken } from "../../lib/api";
import type { OutboxEntry } from "../../lib/outbox";
import { onHubEvent } from "../../lib/store";

export interface AcceptedSend extends Pick<OutboxEntry, "id" | "text" | "images" | "at" | "acceptedAt"> {
  /** Its POST has no answer yet. */
  posting?: boolean;
  /** It went behind a running turn. */
  queueing?: boolean;
}

/** The waits between reads of one round. The report normally follows within a second; a node retries a failed one
 *  every 30 s. After the last read SENT_GRACE_MS still ends the wait. */
export const CANCELLED_ASK_MS = [300, 1_000, 3_000, 8_000, 20_000];

/** Whether the row says that no turn runs. An unknown state or a question leaves the queue as it is. */
const turnOver = (state: string) => state !== "working" && state !== "needs_you" && state !== "unknown";

/** Reads the receipts of the accepted sends when a turn ends, this page's Stop is answered or the connection returns.
 *  Only a cancellation changes a send: a read shows in the transcript, and anything else keeps waiting. Returns what to
 *  call once a Stop is answered: a message sent right after it can start a turn before the list shows this one over. */
export function useCancelledSends({ mid, sid, state, sends, onCancelled }: {
  mid: string;
  sid: string;
  state: string;
  sends: AcceptedSend[];
  onCancelled: (id: string, patch: Partial<OutboxEntry>) => void;
}): () => void {
  const now = useRef(sends);
  now.current = sends;
  const due = useRef(new Set<string>()); // sent before a turn ended
  const begun = useRef(new Set<string>()); // a round began after the hub accepted it
  const [round, setRound] = useState(0);
  const over = turnOver(state);

  const begin = useCallback(() => {
    if (!now.current.length) return;
    for (const send of now.current) {
      due.current.add(send.id);
      if (!send.posting) begun.current.add(send.id);
    }
    setRound((n) => n + 1);
  }, []);

  useEffect(() => () => {
    due.current.clear();
    begun.current.clear();
  }, [mid, sid]);
  const wasWorking = useRef(false);
  useEffect(() => {
    if (over && wasWorking.current) begin();
    if (over || state === "working") wasWorking.current = !over;
  }, [over, state, begin]);
  // A short drop never shows as offline, so only the hello says that a push may have been missed.
  useEffect(() => onHubEvent("hello", begin), [begin]);
  // The POST can be answered after the Stop that cancelled its message.
  useEffect(() => {
    if (sends.some((s) => !s.posting && !begun.current.has(s.id) && (due.current.has(s.id) || (over && s.queueing)))) begin();
  }, [sends, over, begin]);

  const ask = useEffectEvent(async (send: AcceptedSend) => {
    const { readReceipt } = await import("../../lib/outbox-receipts");
    const at = Date.now(), token = getToken(), tokenOwner = credentialOwner();
    const current = () => getToken() === token && credentialOwner() === tokenOwner;
    const { patch, gone } = await readReceipt(mid, sid, { ...send, state: "sent" }, { token, tokenOwner, isAuthContextCurrent: current });
    if (gone) due.current.delete(send.id);
    if (!patch?.cancelled || !current() || !now.current.some((s) => s.id === send.id)) return;
    due.current.delete(send.id);
    onCancelled(send.id, { ...patch, asked: { at, ok: true } });
  });
  useEffect(() => {
    if (!round) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    const next = (step: number) => {
      if (step === CANCELLED_ASK_MS.length) return;
      timer = setTimeout(() => {
        const waiting = now.current.filter((s) => due.current.has(s.id));
        if (!waiting.length) return;
        void Promise.allSettled(waiting.filter((s) => !s.posting).map((s) => ask(s))).then(() => { if (active) next(step + 1); });
      }, CANCELLED_ASK_MS[step]);
    };
    next(0);
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [round, mid, sid]);
  return begin;
}
