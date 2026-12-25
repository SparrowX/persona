// The pipeline-state reads the task tray, the dock and the task lists need on the first screen. The rest of
// role-pipeline-status.ts (words, tones, stopped stages, summaries) and the recovery UI load with the pipeline
// views that draw them.
import type {
  RolePipelineAttentionState, RolePipelineEffectiveState, RolePipelineState, RolePipelineSummary,
} from "../../lib/task-core-wire";

export type EffectiveSource = RolePipelineState | Pick<RolePipelineSummary, "state" | "effective_state"> | undefined;

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
export function rolePipelineEffectiveState(source: EffectiveSource): RolePipelineEffectiveState | undefined {
  if (!source) return undefined;
  return typeof source === "string" ? source : source.effective_state ?? source.state;
}

/** True while the pipeline is an open collaboration run for conversation/dock/tray filters: everything except the
 *  settled states (completed, cancelled, task_waiting, closed). */
export function isOpenPipelineState(state: RolePipelineEffectiveState | RolePipelineState | undefined): boolean {
  return state !== undefined && state !== "completed" && state !== "cancelled" && state !== "task_waiting" && state !== "closed";
}

type AttentionSource = Pick<RolePipelineSummary, "state" | "effective_state" | "attention_state" | "owner_action_required">;
type DockTodo = {
  id: string;
  done_at?: string | null;
  cancelled_at?: string | null;
  phase?: string;
  failed_start_superseded?: boolean;
  origin?: string;
  effective_direction_id?: string;
  direction_id?: string;
  ask?: { asked_at?: string } | null;
  ask_pending?: boolean;
  decision_review?: { review_at?: string; dismissal_id?: string } | null;
  decision_later?: { round_at?: string } | null;
  supervision?: { supervisor?: string; state?: string; parked?: unknown; reviews?: { at?: string }[] } | null;
  view?: { section?: string } | null;
  wait?: unknown;
  role_pipeline?: RolePipelineSummary;
};

const settledState = (state: RolePipelineEffectiveState | undefined): boolean =>
  state === undefined || state === "completed" || state === "cancelled" || state === "closed" || state === "task_waiting";

/** The single authoritative attention category of a pipeline summary. Newer managers project attention_state and
 *  owner_action_required; an older manager falls back to the same rules from effective_state. */
export function rolePipelineAttention(source: AttentionSource | undefined): RolePipelineAttentionState {
  if (!source) return "terminal";
  if (source.attention_state) return source.attention_state;
  const state = rolePipelineEffectiveState(source);
  if (settledState(state)) return "terminal";
  if (typeof source.owner_action_required === "boolean") {
    return source.owner_action_required ? "owner_action_required" : "auto_processing";
  }
  // Older managers omit attention_state: needs_user, blocked, failed and interrupted ask for the owner; ready,
  // running, rework, pending_review, receipt_missing, usage_limit and task_waiting are handled automatically.
  return state === "needs_user" || state === "blocked" || state === "failed" || state === "interrupted"
    ? "owner_action_required" : "auto_processing";
}

/** Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
 *  superseded and completed tasks never show. An older manager falls back to its effective state and the task's own
 *  closure clocks, keeping only a real failed start that closed on launch. */
export function rolePipelineVisibleInDock(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  if (!summary) return false;
  if (todo.cancelled_at || todo.failed_start_superseded === true || todo.phase === "done" || todo.phase === "cancelled") return false;
  const state = rolePipelineEffectiveState(summary);
  // A closed task never lingers, even if a stale summary still says it is visible; only a real failed start that
  // closed on launch (the manager set done_at alone) stays visible.
  if (todo.done_at && state !== "failed") return false;
  if (typeof summary.visible_in_dock === "boolean") return summary.visible_in_dock;
  return isOpenPipelineState(state);
}

/** A parked or externally waiting pipeline is handled outside the dock's "needs you" count. */
export function rolePipelineParked(todo: Pick<DockTodo, "supervision" | "view" | "wait">): boolean {
  if (todo.supervision?.state === "parked" || Boolean(todo.supervision?.parked)) return true;
  if (todo.view?.section === "can_wait") return true;
  return todo.wait != null && todo.supervision?.state !== "needs_user";
}

/** Whether this pipeline belongs in the owner's "needs you" count: visible in the dock, the server (or an older
 *  manager's state) says owner action is required, and it is not parked outside the owner's action. */
export function rolePipelineNeedsOwner(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  if (!summary || !rolePipelineVisibleInDock(todo)) return false;
  if (rolePipelineAttention(summary) !== "owner_action_required") return false;
  if (rolePipelineParked(todo)) return false;
  // Older managers did not fold a supervisor's own needs_user round into the task's phase; a dismissed or deferred
  // supervisor round is not the owner's action. Newer managers project the authoritative attention_state instead.
  if (!summary.attention_state && typeof summary.owner_action_required !== "boolean" &&
    rolePipelineEffectiveState(summary) === "needs_user" && todo.supervision?.state === "needs_user") {
    const dismissed = !!todo.decision_review?.dismissal_id &&
      todo.decision_review.review_at === (todo.supervision.reviews?.at(-1)?.at || todo.decision_review.review_at);
    const round = todo.ask?.asked_at ?? todo.decision_review?.review_at;
    const deferred = !todo.decision_review?.dismissal_id && !!todo.decision_later?.round_at && todo.decision_later.round_at === round;
    if (dismissed || deferred) return false;
  }
  return true;
}

/** Whether the pipeline is handled automatically (Persona, a stage Agent or the supervisor), not by the owner. */
export function rolePipelineAutoProcessing(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  return Boolean(summary) && rolePipelineVisibleInDock(todo) && rolePipelineAttention(summary) === "auto_processing";
}

/** The conversation-task membership shared by the tray, the dock and the task lists: the server attribution fields
 *  first (origin, supervisor, direction), then the conversation's own plans, task cards and feed for an older Hub.
 *  The main conversation watches every task. */
export function rolePipelineInConversation(
  todo: Pick<DockTodo, "id" | "origin" | "effective_direction_id" | "direction_id" | "supervision">,
  conversation: string,
  isMain: boolean,
  handedOut?: ReadonlySet<string>,
): boolean {
  if (isMain) return true;
  if (!conversation) return false;
  // A task handed to another supervisor belongs to that supervisor, not to its origin or direction (#34324).
  const supervisor = todo.supervision?.supervisor?.trim();
  if (supervisor) return supervisor === conversation || Boolean(handedOut?.has(todo.id));
  return todo.origin === conversation ||
    todo.effective_direction_id === conversation ||
    todo.direction_id === conversation ||
    Boolean(handedOut?.has(todo.id));
}
