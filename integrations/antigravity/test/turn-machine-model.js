// The model that turn-machine.test.js and turn-machine-property.test.js run around the transitions of
// src/turn-machine.ts: when a foreground may settle, how a queue moves, and the state that a trace starts from. The
// runtime does not call it (its own gate is selectForegroundCompletion in src/turn-lifecycle.ts), so it is not packed.
// Its Go mirror is server/internal/node/agentexec/agy/turnfsm.
import { isReleased } from "../lib/turn-machine.js";

export function foregroundWorkActive(work) {
  return work.activeThought || work.pendingThought || work.runningToolCalls > 0;
}

/**
 * The hard guard that blocks every foreground settle, as `canSettle` in src/turn-lifecycle.ts does for
 * `completionDue` and `selectForegroundCompletion`; the sticky `bgSettledIndex` latch is part of it so a
 * settled cycle cannot settle twice before a new input wakes it.
 */
export function canSettleCycle(s) {
  return s.bgSettledIndex === undefined && !s.failed && !s.cancelled &&
    !s.pendingDetach && !s.compaction;
}

/** Record the accepted foreground completion: set the sticky bg-settle latch. */
export function applyForegroundSettled(s, index) {
  s.bgSettledIndex = index;
  s.yielded = false;
  return ["endLiveTracker", "releaseNativePrompt", "sessionsChanged"];
}

/** Record a yielded / unknown-or-stale foreground outcome. */
export function applyYielded(s, stale) {
  s.yielded = true;
  const effects = ["streamEnd", "releaseNativePrompt", "sessionsChanged"];
  if (stale)
    effects.push("markStaleWorking", "parkQueue");
  return effects;
}

export function applyCancelled(s) {
  s.cancelled = true;
  return ["releaseNativePrompt", "sessionsChanged"];
}

export function applyFailed(s) {
  s.failed = true;
  return ["parkQueue", "sessionsChanged"];
}

export function applyDetached(s) {
  s.pendingDetach = true;
  return ["sessionsChanged"];
}

export function applyCompaction(s, active) {
  s.compaction = active;
  return ["sessionsChanged"];
}

const deny = (reason) => ({ allowed: false, reason });

/**
 * Pure foreground-settle gate. Encodes the four hard invariants at the decision
 * boundary: terminal/guard state and the per-cycle latch block; active foreground work
 * and unaligned/unmatched replies block; timing must be due. The bg/grace fast path
 * additionally needs stream agreement plus a live background task or native idle.
 */
export function evaluateForegroundSettle(s, e) {
  if (s.cancelled)
    return deny("cancelled");
  if (s.failed)
    return deny("failed");
  if (s.pendingDetach)
    return deny("pending_detach");
  if (s.compaction)
    return deny("compaction");
  // The latch only protects the already-settled cycle; steerSent atomically clears it for
  // the next inputCount, so a stale latch can never block a new cycle.
  if (s.bgSettledIndex !== undefined)
    return deny("already_settled");
  const silence = e.now - s.foregroundAt;
  const quietDue = e.quietMs > 0 && silence >= e.quietMs;
  const graceDue = e.graceMs > 0 && silence >= e.graceMs && !!s.streamingText.trim();
  const latestEnded = s.latestPromptEndedAt !== undefined;
  const forced = e.forceAfter !== undefined;
  if (!latestEnded && !quietDue && !graceDue && !forced)
    return deny("not_due");
  // No premature idle: thought, pending thought or a running tool call keeps the turn
  // foreground-active even when a reply-shaped step exists.
  if (foregroundWorkActive(e))
    return deny("foreground_work_active");
  if (!e.hasCompletedReply)
    return deny("no_completed_reply");
  // The transcript reply must belong to the current inputCount / branch / cursor floor.
  if (!e.replyAligned)
    return deny("reply_unaligned");
  // The grace fast path settles early on background work; it still needs the stream to
  // match and evidence that something real remains running (or native idle). The quiet
  // and latest-ended paths already waited long enough.
  if (!quietDue && !latestEnded && !forced) {
    if (!e.streamMatchesReply)
      return deny("stream_mismatch");
    if (!e.freshBackgroundTask && !e.nativeIdle)
      return deny("no_bg_or_native_idle");
  }
  return { allowed: true };
}

function queueHead(queue) {
  return queue.find((entry) => entry.sendable);
}

/**
 * Pure queue-driving decision. Mirrors the runtime split between an in-turn steer
 * (`sendTurn` steer branch) and the released handoff / continuation (`PromptSession.next`
 * readiness). Invariant: a released foreground with a compatible sendable head can never
 * be told to wait indefinitely.
 */
export function decideQueueDrive(s, queue, ctx) {
  const head = queueHead(queue);
  if (!head)
    return { op: "idle" };
  if (s.parkQueue)
    return { op: "wait" };
  const released = isReleased(s);
  // An active (not yet released) open prompt accepts a compatible in-turn steer.
  if (!released && ctx.nativeOpen && ctx.steerEnabled && head.compatible) {
    return { op: "steer", id: head.id };
  }
  // PromptSession.next readiness: a pending finish is allowed once the turn is released
  // (or terminal / the worker is gone).
  const ready = !ctx.finishPending || released || s.cancelled || !ctx.procAlive;
  if (!ready)
    return { op: "wait" };
  if (ctx.nativeOpen && !head.compatible)
    return { op: "wait" };
  return { op: "dispatch", id: head.id };
}

export function createTurnMachineState(now = 0, inputCount = 1) {
  return {
    inputCount,
    bgSettledIndex: undefined,
    lastBgReplyIndex: undefined,
    yielded: false,
    latestPromptEndedAt: undefined,
    foregroundAt: now,
    hardLimitAt: now,
    foregroundWorkAt: undefined,
    streamingText: "",
    cancelled: false,
    failed: false,
    pendingDetach: false,
    compaction: false,
    activeThought: false,
    pendingThought: false,
    runningToolCalls: 0,
    quietMs: 5_000,
    graceMs: 5_000,
    hasCompletedReply: false,
    replyAligned: false,
    streamMatchesReply: false,
    freshBackgroundTask: false,
    nativeIdle: false,
    settledMemory: false,
    markerWritten: false,
    liveGeneration: 0,
    settledInputCount: undefined,
    steerCount: 0,
  };
}

/** Build the settle evidence snapshot from the canonical state plus the logical clock. */
export function settleEvidence(s, now) {
  return {
    now,
    quietMs: s.quietMs,
    graceMs: s.graceMs,
    activeThought: s.activeThought,
    pendingThought: s.pendingThought,
    runningToolCalls: s.runningToolCalls,
    hasCompletedReply: s.hasCompletedReply,
    replyAligned: s.replyAligned,
    streamMatchesReply: s.streamMatchesReply,
    freshBackgroundTask: s.freshBackgroundTask,
    nativeIdle: s.nativeIdle,
    forceAfter: s.forceAfter,
  };
}
