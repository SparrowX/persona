// What the hub's receipt of a sent message (GET /api/v1/ops/{id}) means for its bubble, and which messages the hub took
// after it. Loaded when a message waits on its receipt, to stay off the first screen; without it the bubble just stays.
import { t } from "../i18n";
import { api, ApiError, credentialOwner, getToken, isWriteBlockedByCompat, sessionPath } from "./api";
import type { Seen } from "./echo";
import { activityOf, isUUID } from "./format";
import { getState, onHubEvent, subscribe } from "./store";
import { checkOutbox, clearFailure, CLOCK_SLACK_MS, FAILED_RETENTION_MS, failureDetails, heldOnComputer, inDoubtReason, isFastSettleCommand, outboxEntry, outboxKey, retryOutboxEntry, type ClientOperation, type OutboxCheck, type OutboxEntry } from "./outbox";
import { timeNs, timeOrNaN } from "./times";
import { isKept, type KeptReply } from "./undelivered";
import { toast } from "../ui/atoms";

// How often, and how many times, to ask again about a send a reload cut off while the hub is still delivering it.
const PENDING_ASK_MS = 1_500;
const PENDING_ASKS = 20;

/** Whether the model read the message, as the hub's receipt says: the one place that knows the field. A hub that does
 *  not say, or a computer that cannot tell, leaves it unconfirmed. */
const modelInput = (op: ClientOperation): "read" | "cancelled" | "unconfirmed" =>
  op.model_input === "read" || op.model_input === "cancelled" ? op.model_input : "unconfirmed";

function messageOperation(op: ClientOperation, mid: string, sid: string, id: string): boolean {
  // Go stores r.URL.Path, already decoded once. Compare the raw ids directly: decoding the receipt again would turn a
  // literal "%2F" in an id into a slash. Also accept the previously encoded form for compatibility.
  const decoded = `/api/v1/sessions/${mid}/${sid}/messages`, encoded = `/api/v1${sessionPath(mid, sid)}/messages`;
  return typeof op?.id === "string" && op.id.toLowerCase() === id.toLowerCase() && op.kind === "message" &&
    (op.target?.path === decoded || op.target?.path === encoded);
}

/** The saved HTTP outcome, when the hub recorded one. A recovered operation may have no result. */
function operationOutcome(op: ClientOperation): ApiError | undefined {
  const saved = op.result;
  if (!saved?.body || typeof saved.status !== "number") return;
  try {
    const bytes = Uint8Array.from(atob(saved.body), (c) => c.charCodeAt(0));
    const body = JSON.parse(new TextDecoder().decode(bytes)) as Record<string, unknown>;
    const message = typeof body.error === "string" && body.error ? body.error : `HTTP ${saved.status}`;
    return new ApiError(saved.status, message, body);
  } catch {
    // Missing or unreadable results have only the operation's state.
  }
}

interface Verdict {
  result: OutboxCheck;
  patch?: Partial<OutboxEntry>;
  /** The model read it: the bubble goes. */
  gone?: true;
}

export async function readReceipt(mid: string, sid: string, entry: OutboxEntry, auth: Parameters<typeof api>[1]): Promise<Verdict> {
  let op: ClientOperation | undefined;
  let missing = false;
  let unavailable = false;
  try {
    const ask = () => api<ClientOperation>(`/ops/${encodeURIComponent(entry.id)}`, auth);
    op = await ask();
    for (let i = 0; entry.restored && entry.state === "failed" && !entry.checkFailed && op.state === "pending" && i < PENDING_ASKS; i++) {
      await new Promise((done) => setTimeout(done, PENDING_ASK_MS));
      op = await ask();
    }
  } catch (err) {
    // A gateway or an older hub can return its own 404. Only the operation lookup can prove there is no receipt.
    missing = err instanceof ApiError && err.status === 404 && err.isJson && err.code === "not_found" && err.body.error === "no such operation";
    unavailable = !missing;
  }
  return judge(op, missing, entry, mid, sid) ?? { result: unavailable ? "unavailable" : "unknown" };
}

/** What a receipt settles; undefined when it settles nothing. `missing`: the hub says it has no such operation. */
export function judge(op: ClientOperation | undefined, missing: boolean, entry: OutboxEntry, mid: string, sid: string): Verdict | undefined {
  const settled = { clearable: undefined, checkFailed: undefined, unconfirmedEcho: undefined };
  const receipt = op && messageOperation(op, mid, sid, entry.id) ? op : undefined;
  const outcome = receipt && operationOutcome(receipt);
  const delivered = receipt?.state === "failed" || receipt?.state === "unknown" ? outcome?.body.delivered : undefined;
  if (receipt && (receipt.state === "done" || delivered === "yes")) {
    // "later": the hub keeps it to send by itself, which is no delivery yet. A command never reaches the model.
    if (isKept(outcome?.body as KeptReply | undefined) || (!entry.lostImages && isFastSettleCommand(entry))) {
      return { result: "applied", patch: { ...clearFailure, ...settled, state: "sent", newId: undefined, inDoubt: undefined,
        acceptedAt: entry.state === "sent" ? entry.acceptedAt : Date.now() } };
    }
    const read = modelInput(receipt);
    if (read === "read") return { result: "applied", gone: true };
    const cancelled = read === "cancelled" ? true : undefined;
    if (entry.delivered && entry.cancelled === cancelled) return { result: "unread" };
    return { result: "unread", patch: { ...clearFailure, ...settled, state: "failed", inDoubt: true, unconfirmedEcho: true, checkFailed: cancelled ? undefined : true, newId: false,
      delivered: true, cancelled, takenAt: receipt.created_at, error: t(cancelled ? "lib-outbox.cancelled" : "lib-outbox.delivered_unread") } };
  }
  if (entry.state === "sent") return undefined;
  if (receipt?.state === "failed" || delivered === "none") {
    const failure = outcome ? failureDetails(outcome) : { ...clearFailure, error: t("lib-outbox.delivery_failed") };
    return { result: "not_applied", patch: { ...failure, inDoubt: false, newId: true, checkFailed: undefined, unconfirmedEcho: undefined } };
  }
  const age = Date.now() - entry.at;
  // The hub keeps operations for 30 days, longer than a message is kept here, so none means it never got there.
  if (missing && isUUID(entry.id) && age >= 0 && age < FAILED_RETENTION_MS && !entry.lostImages && !inDoubtReason(entry.code, entry.relay)) {
    // The hub claims UUID operations before sending. Reuse the ID so that a concurrent original send still wins once.
    return { result: "not_applied", patch: { ...clearFailure, error: t("lib-outbox.delivery_not_recorded"), inDoubt: false, newId: false, checkFailed: undefined, unconfirmedEcho: undefined } };
  }
  return undefined;
}

/** Recheck before an explicit Resend. The hub answers an already delivered id from its receipt, so sending it
 *  again needs a new id and is allowed only if the bubble already explained the possible duplicate. */
export async function resendOutbox(mid: string, sid: string, id: string, onCheck?: (result: OutboxCheck) => void): Promise<boolean> {
  const entry = outboxEntry(mid, sid, id);
  if (entry?.state !== "failed" || !entry.unconfirmedEcho || entry.lostImages) return false;
  const checked = await checkOutbox(mid, sid, id);
  if (entry.delivered && checked === "unread") return retryOutboxEntry(mid, sid, id, undefined, true).sent;
  onCheck?.(checked);
  if (checked !== "not_applied" || outboxEntry(mid, sid, id)?.inDoubt) return false;
  return retryOutboxEntry(mid, sid, id).sent;
}

export async function runReceiptAction(mid: string, sid: string, entry: OutboxEntry, resend: boolean, waiting: boolean): Promise<void> {
  const notify = (result: OutboxCheck) => {
    if (result === "unavailable") toast(t("lib-outbox.delivery_check_failed"), "error");
    else if (result === "unread") toast(t(waiting ? "lib-outbox.delivered_waiting_echo" : "lib-outbox.delivered_unread"), "info");
    else if (result === "unknown") toast(t(heldOnComputer(entry) ? "lib-outbox.still_held" : "lib-outbox.still_unknown"), "info");
  };
  if (resend) await resendOutbox(mid, sid, entry.id, notify);
  else notify(await checkOutbox(mid, sid, entry.id));
}

const RECHECK_DELAY_MS = 250;
/** How long after its send a cancelled message can still turn out read: the computer looks for 24 hours, and its report
 *  can come a little later. */
const LATE_READ_MS = 25 * 60 * 60 * 1000;
/** Whether the hub's "cancelled" can still change: until an answer that was asked for after that time. */
const cancelledForGood = (entry: OutboxEntry) =>
  Boolean(entry.cancelled && entry.asked?.ok && entry.asked.at >= entry.at + LATE_READ_MS);

/** Coalesce recovery signals across conversations, including ones whose bubbles are off screen. */
export function watchReceipts(
  read: (mid: string, sid: string, id: string, refresh: boolean) => Promise<OutboxCheck>,
  refresh: (key: string) => void,
  eligible: (entry: OutboxEntry) => boolean,
  inFlight: (entry: OutboxEntry) => boolean,
  asked: Set<string>,
): () => void {
  const firstAsk = (entry: OutboxEntry) => Boolean(entry.restored) && !asked.has(entry.id);
  const awaitsRead = (entry: OutboxEntry) => Boolean(entry.delivered && !cancelledForGood(entry) && entry.state === "failed");
  let timer: ReturnType<typeof setTimeout> | undefined;
  let scanAll = false;
  let previous = getState().outbox;
  const schedule = (all: boolean) => {
    if (!Object.keys(previous).length) return;
    scanAll ||= all;
    clearTimeout(timer);
    timer = setTimeout(() => {
      const includeChecked = scanAll;
      scanAll = false;
      if (!getToken() || navigator.onLine === false || isWriteBlockedByCompat()) return;
      const owner = credentialOwner();
      for (const [key, entries] of Object.entries(getState().outbox)) {
        const split = key.indexOf("/");
        if (split <= 0) continue;
        const mid = key.slice(0, split), sid = key.slice(split + 1);
        const jobs = entries
          .filter((entry) => eligible(entry) && !cancelledForGood(entry) && !inFlight(entry)
            && (firstAsk(entry) || (entry.state === "failed" && (includeChecked || (!entry.checkFailed && !entry.delivered)))))
          .map((entry) => {
            if (entry.restored) asked.add(entry.id);
            // One already known to be unread changes nothing on the page unless it was read since: no reread for it.
            return read(mid, sid, entry.id, false).then((result) => entry.delivered && result === "unread" ? "stale" : result);
          });
        // A burst can include several messages from the same chat. Read its open transcript once.
        if (jobs.length) void Promise.all(jobs).then((results) => {
          if (credentialOwner() === owner && results.some((result) => result !== "stale")) refresh(key);
        });
      }
    }, RECHECK_DELAY_MS);
  };
  const recover = () => schedule(true);
  const foreground = () => { if (document.visibilityState === "visible") recover(); };
  const offHello = onHubEvent("hello", recover);
  // The chats with an unread message that were at work: the end of the turn is when a queued one was read or lost.
  const busy = new Set<string>();
  const turnEnded = (outbox: typeof previous): boolean => {
    let ended = false;
    for (const [key, entries] of Object.entries(outbox)) {
      if (!entries.some(awaitsRead)) { busy.delete(key); continue; }
      const split = key.indexOf("/");
      const row = getState().sessions?.[key.slice(0, split)]?.find((s) => s.session_id === key.slice(split + 1));
      if (row && activityOf(row) === "working") busy.add(key);
      else if (row && busy.delete(key)) ended = true;
    }
    return ended;
  };
  const offOutbox = subscribe(() => {
    const next = getState().outbox;
    if (Object.keys(next).length && turnEnded(next) && document.visibilityState === "visible") schedule(true);
    if (next === previous) return;
    const added = Object.entries(next).some(([key, entries]) =>
      entries.some((entry) => eligible(entry) && (firstAsk(entry) || (entry.state === "failed" && !entry.checkFailed && !entry.delivered)) && !previous[key]?.includes(entry)));
    previous = next;
    // A send can become uncertain without a disconnect. This also picks up messages restored when a chat opens.
    if (added && document.visibilityState === "visible") schedule(false);
  });
  window.addEventListener("online", recover);
  window.addEventListener("focus", foreground);
  document.addEventListener("visibilitychange", foreground);
  recover();
  return () => {
    clearTimeout(timer);
    offHello();
    offOutbox();
    window.removeEventListener("online", recover);
    window.removeEventListener("focus", foreground);
    document.removeEventListener("visibilitychange", foreground);
  };
}

/** One read per id: a receipt's time never changes. */
const taken = new Map<string, Promise<string | undefined>>();

function takenAt(mid: string, sid: string, id: string): Promise<string | undefined> {
  const key = `${credentialOwner()}/${outboxKey(mid, sid)}/${id}`;
  let read = taken.get(key);
  if (!read) {
    if (taken.size >= 200) taken.delete(taken.keys().next().value!);
    taken.set(key, read = api<ClientOperation>(`/ops/${encodeURIComponent(id)}`)
      .then((op) => messageOperation(op, mid, sid, id) ? op.created_at : undefined)
      .catch((err: unknown) => {
        if (!(err instanceof ApiError && err.status === 404)) taken.delete(key); // no answer now: ask again later
        return undefined;
      }));
  }
  return read;
}

/** The client_msg_ids, among the messages sent within the clocks' slack of `e`, that the hub took after it; undefined
 *  when none is that near. At most eight are asked about. */
export async function takenAfter(mid: string, sid: string, e: Pick<OutboxEntry, "id" | "at" | "takenAt">, users: Seen[]): Promise<string[] | undefined> {
  const near = [...new Set(users.flatMap((u) => u.client_msg_id && u.client_msg_id !== e.id && isUUID(u.client_msg_id)
    && Math.abs(timeOrNaN(u.ts) - e.at) <= CLOCK_SLACK_MS ? [u.client_msg_id] : []))].slice(-8);
  if (!near.length) return undefined;
  const times = await Promise.all(near.map((id) => takenAt(mid, sid, id)));
  const mine = timeNs(e.takenAt);
  return near.filter((_, i) => {
    const other = timeNs(times[i]);
    return mine !== null && other !== null && other > mine;
  });
}
