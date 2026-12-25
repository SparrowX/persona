// Pure turn-lifecycle transitions for the Antigravity runtime: the steer that joins a turn, its activity, and the
// send-now escape. This module performs no IO, reads no clock and owns no randomness: the runtime executor supplies
// evidence (transcript alignment, active work, timings) and applies the returned effect directives.
//
// The property suite in test/turn-machine-property.test.js drives these same functions inside the model in
// test/turn-machine-model.js. When a foreground settles is decided by src/turn-lifecycle.ts.

export const BG_WAIT_GRACE_MS = 5_000;

/**
 * Side effects the IO executor must perform after a transition. The machine only
 * decides *that* they are required; runtime.js owns file writes, ACP calls and the
 * live-tracker handle.
 */
export type LifecycleEffect =
  | "clearSettledTurn"
  | "clearCompletionMarker"
  | "clearBackgroundSettleCache"
  | "commitLiveText"
  | "rebuildLiveTracker"
  | "endLiveTracker"
  | "streamEnd"
  | "clearStaleWorking"
  | "markLiveOwner"
  | "clearPromptFailures"
  | "parkQueue"
  | "markStaleWorking"
  | "releaseNativePrompt"
  | "sessionsChanged";

/**
 * The subset of a runtime `turn` object that carries the cross-cycle settle latch.
 * Every field here is a plain scalar the machine may atomically move.
 */
export interface SettleLatch {
  /** Ordinal of the latest confirmed explicit input (the active cycle identity). */
  inputCount: number;
  /** Step index at which the previous foreground was background-settled; sticky latch. */
  bgSettledIndex?: number;
  /** Floor cursor remembered from the last bg settle so the old reply is not reselected. */
  lastBgReplyIndex?: number;
  /** True when the turn was yielded as unknown/stale rather than settled. */
  yielded: boolean;
  /** Timestamp (logical clock) at which the latest prompt reply ended. */
  latestPromptEndedAt?: number;
  /** Timestamp (logical clock) of the last foreground activity. Also the quiet/grace anchor. */
  foregroundAt: number;
  /**
   * Stable anchor for the global foreground hard cap (16-minute limit). It tracks
   * genuine foreground activity but is NOT moved by a steer: steering a still-open
   * prompt must never extend the hard deadline (#35511 regression guard).
   */
  hardLimitAt?: number;
  /** Timestamp of the last foreground work (thought/tool/stream progress). */
  foregroundWorkAt?: number;
  /** Current streamed foreground text (empty when no stream is present). */
  streamingText: string;
  cancelled: boolean;
  failed: boolean;
  pendingDetach: boolean;
  /** Truthy while compaction bookkeeping is active (object in runtime, boolean here). */
  compaction?: unknown;
}

/** A foreground cycle is released to the UI when it was bg-settled or yielded. */
export function isReleased(s: Pick<SettleLatch, "yielded" | "bgSettledIndex">): boolean {
  return s.yielded || s.bgSettledIndex !== undefined;
}

/**
 * Atomically confirm a steered input into the still-open native prompt and open a new
 * foreground cycle.
 *
 * The `inputCount` advance and the reset of every previous-cycle settle residue happen
 * in one transition, so a downstream callback ordering cannot leave a stale
 * `bgSettledIndex` (the #35511 false-working / queue-blocking defect). Returns the IO
 * directives the executor must apply in order.
 */
export function steerSent(s: SettleLatch, now: number): LifecycleEffect[] {
  s.inputCount += 1;
  // Remember the old settle floor before dropping the latch so the stale reply cannot be
  // selected again for the new cycle.
  if (s.bgSettledIndex !== undefined) s.lastBgReplyIndex = s.bgSettledIndex;
  // Atomically clear the previous cycle's background-settle latch and yield state.
  s.bgSettledIndex = undefined;
  s.yielded = false;
  s.latestPromptEndedAt = undefined;
  // Restart the silence/grace window at the confirmed injection; the new reply must earn
  // its own quiet period instead of inheriting Turn 1's age. The hard-cap anchor
  // (`hardLimitAt`) is deliberately left untouched so a steer cannot extend the global
  // foreground deadline.
  s.foregroundAt = now;
  return [
    "clearSettledTurn",
    "clearCompletionMarker",
    "clearBackgroundSettleCache",
    "clearPromptFailures",
    "rebuildLiveTracker",
    "sessionsChanged",
  ];
}

/**
 * Foreground activity observed from an export / stream callback (`markForeground`).
 * Reopens a bg-settled or yielded cycle. When the bg-settle latch is cleared the
 * executor must commit the already-streamed text *before* the machine clears the
 * streaming buffer; that ordering is represented by the returned `commitLiveText`
 * directive preceding the state reset.
 */
export function markForegroundActivity(
  s: SettleLatch & { foregroundWorkAt?: number },
  at: number,
  work: boolean,
): LifecycleEffect[] {
  const effects: LifecycleEffect[] = [];
  if (s.latestPromptEndedAt !== undefined && at > s.latestPromptEndedAt) {
    s.latestPromptEndedAt = undefined;
  }
  s.foregroundAt = at;
  // Genuine foreground activity refreshes the hard-cap anchor (the historical phase
  // semantics), but the steer transition is the only one that restarts foregroundAt
  // without moving hardLimitAt.
  s.hardLimitAt = at;
  if (work) s.foregroundWorkAt = at;
  if (!s.yielded && s.bgSettledIndex === undefined) return effects;

  if (s.bgSettledIndex !== undefined) {
    // The executor commits turn.streamingText while it still holds the prior reply.
    effects.push("commitLiveText");
    s.lastBgReplyIndex = s.bgSettledIndex;
    s.bgSettledIndex = undefined;
    effects.push("clearSettledTurn", "clearCompletionMarker", "clearBackgroundSettleCache");
  }
  const wasYielded = s.yielded;
  s.yielded = false;
  if (wasYielded) effects.push("clearStaleWorking", "markLiveOwner");
  effects.push("clearPromptFailures", "rebuildLiveTracker", "sessionsChanged");
  return effects;
}

/**
 * Send-now escape decision for the waiting/open-prompt tail of `sendNow`
 * (#32423). A sendable head exists and the runner is in the waiting gate
 * (`waiting && (!finishPending || released)`). When the open native prompt is
 * not handoff-eligible the old code threw `queuedPromptBusy` for the whole
 * cell, permanently trapping a compatible-ish head behind background work.
 * The correction is to cancel the held wait and let the unchanged FIFO pump
 * release the preserved head as a fresh turn. A busy refusal survives only when
 * cancellation is not safe (for example an owner approval/question pending).
 * This is the TypeScript twin of `turnfsm.DecideSendNow`.
 */
export type SendNowEscape =
  | { op: "no_head" }
  | { op: "wake" }
  | { op: "cancel_admit" }
  | { op: "fallthrough_cancel" }
  | { op: "busy"; reason: "cancel_unavailable" };

export interface SendNowEscapeInput {
  hasHead: boolean;
  waiting: boolean;
  finishPending: boolean;
  released: boolean;
  nativeOpen: boolean;
  handoffEligible: boolean;
  /** False only when the held wait cannot be cancelled safely. */
  cancelAvailable: boolean;
}

export function decideSendNowEscape(input: SendNowEscapeInput): SendNowEscape {
  if (!input.hasHead) return { op: "no_head" };
  const inWaitingGate = input.waiting && (!input.finishPending || input.released);
  if (!inWaitingGate) return { op: "fallthrough_cancel" };
  if (input.nativeOpen && !input.handoffEligible) {
    if (!input.cancelAvailable) return { op: "busy", reason: "cancel_unavailable" };
    return { op: "cancel_admit" };
  }
  return { op: "wake" };
}
