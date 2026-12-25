// @vitest-environment jsdom
// A Direction Leader's concurrent pipeline strip: it projects the direction's active to-dos' summaries, filters by the
// direction, collapses, and loads the dynamic catalog only from a swap.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Todo } from "../../lib/todos";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";

vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api: vi.fn() }));
import { getFeedState } from "../../lib/feed";
import { getState } from "../../lib/store";
import DirectionPipelineStrip from "./DirectionPipelineStrip";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getFeedState(), { feeds: {}, plans: {}, taskCards: {} });
});

const summary = (state: RolePipelineSummary["state"], role: string): RolePipelineSummary => ({
  state, current: 1, total: 2, rework_rounds: state === "rework" ? 1 : 0, max_rework_rounds: 2,
  stages: [{ id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug(role), current: true }, { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review") }],
  last_finding: state === "rework" ? "missing test" : undefined,
  updated_at: "2026-12-14T01:00:00Z",
});
const todo = (id: string, direction: string, state: RolePipelineSummary["state"], done = false): Todo => ({
  id, title: id, effective_direction_id: direction, done_at: done ? "2026-12-14T01:00:00Z" : undefined,
  role_pipeline: summary(state, "@dev"),
} as unknown as Todo);

it("shows only the direction's active pipelines, with rework kept visible", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [
      todo("t1", "dir_a", "running"),
      todo("t2", "dir_a", "rework"),
      todo("t3", "dir_b", "running"),
      todo("t4", "dir_a", "pending_review", true),
      { ...todo("t5", "dir_a", "running"), role_pipeline: undefined } as unknown as Todo,
    ],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const strip = host.querySelector("[data-direction-pipeline-strip]");
  expect(strip?.getAttribute("data-direction-pipeline-count")).toBe("2");
  expect(host.querySelectorAll("[data-direction-pipeline-card]")).toHaveLength(2);
  expect(host.querySelector("[data-direction-pipeline-rework]")?.textContent).toContain("1/2");
  expect(host.querySelector("[data-direction-pipeline-strip]")?.getAttribute("aria-label")).toContain("Release");
});

it("draws nothing while the switch is off or the direction has no active pipeline", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: false, conversations: [] },
    todos: [todo("t1", "dir_a", "running")],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.textContent).toBe("");
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] }, todos: [todo("t2", "dir_b", "running")] });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.textContent).toBe("");
});

it("collapses to the summary row", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [todo("t1", "dir_a", "running")],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const button = host.querySelector<HTMLButtonElement>("[data-direction-pipeline-collapse]")!;
  act(() => button.click());
  expect(host.querySelector("[data-direction-pipeline-cards]")).toBeNull();
  expect(host.querySelector("[data-direction-pipeline-strip]")).not.toBeNull();
});

// #33033: a card whose stage Agent stopped on an error says the task's status instead of Running.
it("names a stopped card's task status instead of Running", () => {
  const stopped = { ...todo("t1", "dir_a", "running"), created_at: "2026-12-14T01:00:00Z", updated_at: "2026-12-14T01:00:00Z",
    agents: [{ machine_id: "mac_1", session_id: "s1", linked_at: "2026-12-14T01:00:00Z" }] } as unknown as Todo;
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [stopped, todo("t2", "dir_a", "running")],
    sessions: { mac_1: [{ machine_id: "mac_1", session_id: "s1", title: "", cwd: "/code", state: "unread", status: "unread", updated_at: "2026-12-14T01:00:00Z", turn_error: "Not logged in · Please run /login" }] },
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const card = host.querySelector('[data-direction-pipeline-card="t1"]');
  expect(card?.getAttribute("data-direction-pipeline-stopped")).toBe("interrupted");
  expect(card?.querySelector("[data-direction-pipeline-stopped-label]")?.textContent).toBe("已中断");
  expect(card?.textContent).not.toContain("运行中");
  const other = host.querySelector('[data-direction-pipeline-card="t2"]');
  expect(other?.getAttribute("data-direction-pipeline-stopped")).toBeNull();
  expect(other?.textContent).toContain("运行中");
});

it("shows compact verify seat pills on a parallel verification stage", () => {
  const parallel: Todo = {
    ...todo("t1", "dir_a", "running"),
    role_pipeline: {
      state: "running", current: 1, total: 2, rework_rounds: 0, max_rework_rounds: 2, updated_at: "2026-12-14T01:00:00Z",
      stages: [
        { id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
        { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review"), current: true, verify_seats: [
          { role: collaborationRoleSlug("@review"), state: "passed" },
          { role: collaborationRoleSlug("@qa"), state: "running" },
        ] },
      ],
    },
  };
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [parallel],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const pills = [...host.querySelectorAll("[data-verify-seat]")];
  expect(pills.map((p) => p.getAttribute("data-verify-seat-state"))).toEqual(["passed", "running"]);
  expect(host.querySelector("[data-direction-pipeline-seats]")?.textContent).toContain("@qa");
  expect(host.querySelector("[data-direction-pipeline-collapse]")).not.toBeNull();
});
it("hides hot-swap only on a card whose current stage is a parallel verification group", () => {
  const parallel: Todo = {
    ...todo("t1", "dir_a", "running"),
    role_pipeline: {
      state: "running", current: 1, total: 2, rework_rounds: 0, max_rework_rounds: 2, updated_at: "2026-12-14T01:00:00Z",
      stages: [
        { id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
        { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review"), current: true, verify_seats: [
          { role: collaborationRoleSlug("@review"), state: "running" },
          { role: collaborationRoleSlug("@qa"), state: "running" },
        ] },
      ],
    },
  };
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [parallel, todo("t2", "dir_a", "running")],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.querySelector<HTMLButtonElement>('[data-direction-pipeline-card="t1"] [data-direction-pipeline-swap]')?.disabled).toBe(true);
  expect(host.querySelector<HTMLButtonElement>('[data-direction-pipeline-card="t2"] [data-direction-pipeline-swap]')?.disabled).toBe(false);
  expect(host.querySelector('[data-direction-pipeline-card="t1"] [data-direction-pipeline-seats]')).not.toBeNull();
});

it("keeps a real startup failure visible after done_at and marks the ready stage red", () => {
  const failed: Todo = {
    ...todo("t_fail", "dir_a", "ready", true),
    role_pipeline: {
      state: "ready", effective_state: "failed", current: 0, total: 2, rework_rounds: 0, max_rework_rounds: 2,
      stages: [
        { id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug("@dev") },
        { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review") },
      ],
      updated_at: "2026-12-14T01:00:00Z",
    },
  };
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [failed],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.querySelector("[data-direction-pipeline-strip]")?.getAttribute("data-direction-pipeline-count")).toBe("1");
  const card = host.querySelector('[data-direction-pipeline-card="t_fail"]');
  expect(card?.getAttribute("data-direction-pipeline-state")).toBe("failed");
  expect(card?.getAttribute("data-direction-pipeline-stopped")).toBe("failed");
  const glyph = [...(card?.querySelectorAll("span") ?? [])].find((el) => el.textContent === "!");
  expect(glyph?.className).toContain("text-red");
  const role = [...(card?.querySelectorAll("span") ?? [])].find((el) => el.textContent === collaborationRoleSlug("@dev"));
  expect(role?.className).toContain("font-medium");
});


it("uses server visible_in_dock and attention_state and offers suggested recovery actions", () => {
  const auto: Todo = {
    ...todo("t_auto", "dir_a", "running"),
    role_pipeline: {
      state: "running", effective_state: "receipt_missing", current: 0, total: 2, rework_rounds: 0, max_rework_rounds: 2,
      visible_in_dock: true, attention_state: "auto_processing", owner_action_required: false, revision: 4,
      handler: { kind: "stage_agent", role: collaborationRoleSlug("@dev"), retry_count: 1, max_retries: 2 },
      suggested_actions: ["nudge_receipt"],
      human_reason: "Stage 1 stopped without sending its result.",
      stages: [
        { id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
        { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review") },
      ],
      updated_at: "2026-12-14T01:00:00Z",
    },
  };
  const owner: Todo = {
    ...todo("t_owner", "dir_a", "needs_user"),
    role_pipeline: {
      state: "needs_user", effective_state: "blocked", current: 1, total: 2, rework_rounds: 0, max_rework_rounds: 2,
      visible_in_dock: true, attention_state: "owner_action_required", owner_action_required: true, revision: 5,
      handler: { kind: "owner" }, suggested_actions: ["unblock", "retry_stage"],
      human_reason: "Stage 2 is blocked and needs your decision.",
      stages: [
        { id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
        { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review"), current: true },
      ],
      updated_at: "2026-12-14T01:00:00Z",
    },
  };
  const hidden: Todo = {
    ...todo("t_hidden", "dir_a", "running"),
    role_pipeline: { ...owner.role_pipeline!, visible_in_dock: false, attention_state: "terminal" },
  };
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [auto, owner, hidden],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.querySelector("[data-direction-pipeline-strip]")?.getAttribute("data-direction-pipeline-count")).toBe("2");
  const autoCard = host.querySelector<HTMLElement>('[data-direction-pipeline-card="t_auto"]')!;
  expect(autoCard.getAttribute("data-direction-pipeline-attention")).toBe("auto_processing");
  expect(autoCard.textContent).toContain("自动处理中");
  expect(autoCard.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("@dev");
  expect(autoCard.querySelector('[data-recovery-action="nudge_receipt"]')).not.toBeNull();
  const ownerCard = host.querySelector<HTMLElement>('[data-direction-pipeline-card="t_owner"]')!;
  expect(ownerCard.getAttribute("data-direction-pipeline-attention")).toBe("owner_action_required");
  expect(ownerCard.textContent).toContain("需你手动处理");
  expect(ownerCard.querySelector('[data-recovery-action="unblock"]')).not.toBeNull();
  expect(host.querySelector('[data-direction-pipeline-card="t_hidden"]')).toBeNull();
});


it("matches the dock and tray attribution: drops other-supervisor tasks and keeps ones named by this conversation's cards, feeds or plans", () => {
  const handedElsewhere = (id: string): Todo => ({
    ...todo(id, "dir_a", "running"),
    manager: "assistant",
    supervision: { supervisor: "dir_other", state: "working" },
  } as unknown as Todo);
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [handedElsewhere("t_dropped"), handedElsewhere("t_card"), handedElsewhere("t_feed"), handedElsewhere("t_plan")],
  });
  // Not named by this direction's own records: the other supervisor owns it.
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.querySelector("[data-direction-pipeline-strip]")).toBeNull();

  Object.assign(getFeedState(), {
    taskCards: { dir_a: [{ id: "card_1", todo_id: "t_card", at: "2026-12-14T01:00:00Z", updated_at: "2026-12-14T01:00:00Z", state: "running" }] },
    feeds: { dir_a: [{ id: "feed_1", conversation: "dir_a", at: "2026-12-14T01:00:00Z", kind: "task", ref: "t_feed" }] },
    plans: { plan_1: { id: "plan_1", conversation: "dir_a", state: "open", created_at: "2026-12-14T01:00:00Z",
      tasks: [{ todo_id: "t_plan" }] } as never },
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const ids = [...host.querySelectorAll<HTMLElement>("[data-direction-pipeline-card]")].map((el) => el.dataset.directionPipelineCard);
  expect(ids).toEqual(expect.arrayContaining(["t_card", "t_feed", "t_plan"]));
  expect(ids).not.toContain("t_dropped");
});

it("filters out tasks owned by another manager", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [
      { ...todo("t_mine", "dir_a", "running"), manager: "assistant" } as unknown as Todo,
      { ...todo("t_other_manager", "dir_a", "running"), manager: "m-other" } as unknown as Todo,
    ],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.querySelector("[data-direction-pipeline-strip]")?.getAttribute("data-direction-pipeline-count")).toBe("1");
  expect(host.querySelector('[data-direction-pipeline-card="t_mine"]')).not.toBeNull();
  expect(host.querySelector('[data-direction-pipeline-card="t_other_manager"]')).toBeNull();
});
