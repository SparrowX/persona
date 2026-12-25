import { describe, expect, it } from "vitest";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";
import {
  rolePipelineAttention, rolePipelineAutoProcessing, rolePipelineInConversation, rolePipelineNeedsOwner,
  rolePipelineParked, rolePipelineVisibleInDock,
} from "./role-pipeline-open";

const rp = (over: Partial<RolePipelineSummary> = {}): RolePipelineSummary => ({
  state: "running",
  current: 0,
  total: 2,
  rework_rounds: 0,
  max_rework_rounds: 2,
  stages: [
    { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
    { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
  ],
  updated_at: "2026-12-23T08:00:00Z",
  ...over,
});

describe("rolePipelineAttention", () => {
  it("prefers the server attention_state and owner_action_required", () => {
    expect(rolePipelineAttention(rp({ effective_state: "receipt_missing", attention_state: "auto_processing", owner_action_required: false }))).toBe("auto_processing");
    expect(rolePipelineAttention(rp({ effective_state: "receipt_missing", attention_state: "owner_action_required", owner_action_required: true }))).toBe("owner_action_required");
    expect(rolePipelineAttention(rp({ effective_state: "completed", attention_state: "terminal", owner_action_required: false }))).toBe("terminal");
    expect(rolePipelineAttention(rp({ effective_state: "failed", attention_state: "auto_processing", owner_action_required: false }))).toBe("auto_processing");
    expect(rolePipelineAttention(rp({ effective_state: "running", owner_action_required: false }))).toBe("auto_processing");
    expect(rolePipelineAttention(rp({ effective_state: "running", owner_action_required: true }))).toBe("owner_action_required");
  });

  it("falls back to effective_state (then raw state) for an older manager", () => {
    expect(rolePipelineAttention(rp({ effective_state: "needs_user" }))).toBe("owner_action_required");
    expect(rolePipelineAttention(rp({ effective_state: "blocked" }))).toBe("owner_action_required");
    expect(rolePipelineAttention(rp({ effective_state: "failed" }))).toBe("owner_action_required");
    expect(rolePipelineAttention(rp({ effective_state: "interrupted" }))).toBe("owner_action_required");
    expect(rolePipelineAttention(rp({ effective_state: "receipt_missing" }))).toBe("auto_processing");
    expect(rolePipelineAttention(rp({ effective_state: "pending_review" }))).toBe("auto_processing");
    expect(rolePipelineAttention(rp({ state: "rework" }))).toBe("auto_processing");
    expect(rolePipelineAttention(rp({ state: "completed" }))).toBe("terminal");
    expect(rolePipelineAttention(rp({ state: "cancelled" }))).toBe("terminal");
  });
});

describe("rolePipelineVisibleInDock", () => {
  it("uses the server visible_in_dock and never keeps closed, cancelled, superseded or completed tasks", () => {
    expect(rolePipelineVisibleInDock({ id: "t", role_pipeline: rp({ visible_in_dock: false, attention_state: "terminal" }) })).toBe(false);
    expect(rolePipelineVisibleInDock({ id: "t", role_pipeline: rp({ visible_in_dock: true, attention_state: "auto_processing" }) })).toBe(true);
    expect(rolePipelineVisibleInDock({ id: "t", done_at: "2026-12-23T08:05:00Z", role_pipeline: rp({ effective_state: "completed", visible_in_dock: true }) })).toBe(false);
    expect(rolePipelineVisibleInDock({ id: "t", cancelled_at: "2026-12-23T08:05:00Z", role_pipeline: rp({ effective_state: "failed", visible_in_dock: true }) })).toBe(false);
    expect(rolePipelineVisibleInDock({ id: "t", failed_start_superseded: true, role_pipeline: rp({ effective_state: "failed", visible_in_dock: true }) })).toBe(false);
    expect(rolePipelineVisibleInDock({ id: "t", phase: "done", role_pipeline: rp({ effective_state: "running", visible_in_dock: true }) })).toBe(false);
    expect(rolePipelineVisibleInDock({ id: "t", phase: "cancelled", role_pipeline: rp({ effective_state: "running", visible_in_dock: true }) })).toBe(false);
  });

  it("keeps a real failed start visible after done_at and hides older-manager settled states", () => {
    expect(rolePipelineVisibleInDock({ id: "t", done_at: "2026-12-23T08:05:00Z", role_pipeline: rp({ state: "ready", effective_state: "failed" }) })).toBe(true);
    expect(rolePipelineVisibleInDock({ id: "t", done_at: "2026-12-23T08:05:00Z", role_pipeline: rp({ state: "running" }) })).toBe(false);
    for (const state of ["completed", "cancelled", "task_waiting", "closed"] as const) {
      expect(rolePipelineVisibleInDock({ id: "t", role_pipeline: rp({ effective_state: state }) })).toBe(false);
    }
  });
});

describe("rolePipelineNeedsOwner / AutoProcessing", () => {
  it("counts owner_action_required once, excluding parked and legacy supervisor rounds", () => {
    expect(rolePipelineNeedsOwner({ id: "t", role_pipeline: rp({ effective_state: "blocked", attention_state: "owner_action_required", owner_action_required: true }) })).toBe(true);
    expect(rolePipelineNeedsOwner({ id: "t", role_pipeline: rp({ effective_state: "receipt_missing", attention_state: "auto_processing", owner_action_required: false }) })).toBe(false);
    expect(rolePipelineAutoProcessing({ id: "t", role_pipeline: rp({ effective_state: "receipt_missing", attention_state: "auto_processing", owner_action_required: false }) })).toBe(true);
    expect(rolePipelineNeedsOwner({ id: "t", view: { section: "can_wait" }, role_pipeline: rp({ effective_state: "needs_user" }) })).toBe(false);
    expect(rolePipelineParked({ supervision: { state: "parked" } })).toBe(true);
    expect(rolePipelineParked({ wait: { kind: "external_event" } })).toBe(true);
    expect(rolePipelineParked({ wait: { kind: "person_reply" }, supervision: { state: "needs_user" } })).toBe(false);
    // Older manager: a deferred or dismissed supervisor needs_user round is not the owner's action.
    const legacy = { effective_state: "needs_user" as const, attention_state: undefined, owner_action_required: undefined };
    expect(rolePipelineNeedsOwner({ id: "t", supervision: { state: "needs_user", reviews: [{ at: "r1" }] }, decision_review: { review_at: "r1", dismissal_id: "d1" }, role_pipeline: rp(legacy) })).toBe(false);
    expect(rolePipelineNeedsOwner({ id: "t", supervision: { state: "needs_user", reviews: [{ at: "r1" }] }, role_pipeline: rp(legacy) })).toBe(true);
    // A visible owner action requires visible_in_dock too.
    expect(rolePipelineNeedsOwner({ id: "t", done_at: "x", role_pipeline: rp({ effective_state: "blocked", attention_state: "owner_action_required", owner_action_required: true, visible_in_dock: true }) })).toBe(false);
  });
});

describe("rolePipelineInConversation", () => {
  it("matches server attribution first and falls back to the conversation's own handed-out ids", () => {
    expect(rolePipelineInConversation({ id: "t", origin: "conv-side" }, "conv-side", false)).toBe(true);
    expect(rolePipelineInConversation({ id: "t", origin: "conv-main" }, "conv-side", false)).toBe(false);
    expect(rolePipelineInConversation({ id: "t", origin: "conv-main" }, "conv-side", true)).toBe(true);
    expect(rolePipelineInConversation({ id: "t", effective_direction_id: "dir-a" }, "dir-a", false)).toBe(true);
    expect(rolePipelineInConversation({ id: "t", direction_id: "dir-a" }, "dir-a", false)).toBe(true);
    expect(rolePipelineInConversation({ id: "t", supervision: { supervisor: "dir-lead" } }, "dir-lead", false)).toBe(true);
    expect(rolePipelineInConversation({ id: "t" }, "conv-side", false, new Set(["t"]))).toBe(true);
    expect(rolePipelineInConversation({ id: "t", origin: "conv-side", supervision: { supervisor: "dir-lead" } }, "conv-side", false)).toBe(false);
    expect(rolePipelineInConversation({ id: "t", origin: "conv-side", supervision: { supervisor: "dir-lead" } }, "dir-lead", false)).toBe(true);
  });
});
