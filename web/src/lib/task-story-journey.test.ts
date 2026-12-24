import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { apiTaskTwin } from "./task-twin";
import { fetchTodoJourney, parseTodoJourney } from "./task-story-journey";

vi.mock("./task-twin", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./task-twin")>();
  return { ...actual, apiTaskTwin: vi.fn() };
});

const response = {
  todo_id: "task-1",
  title: "Fixture",
  events: [{
    id: "event-1",
    at: "2026-12-24T10:00:00Z",
    category: "pr",
    code: "pr_merged",
    params: { pr_title: "PR #1" },
    ref: "pr:1",
    url: "https://example.com/pull/1",
  }],
  count: 1,
  next_action: { action: "verify_work", reason: "accepted_user_check", age_seconds: 0 },
  history_limits: ["reviews_bounded"],
};

beforeEach(() => vi.mocked(apiTaskTwin).mockReset());

describe("current-main TodoJourney adapter", () => {
  it("parses existing typed fields and evidence without adding Story fields", () => {
    const parsed = parseTodoJourney(response);
    expect(parsed?.events[0]).toMatchObject({ code: "pr_merged", ref: "pr:1", url: "https://example.com/pull/1" });
    expect(parsed?.next_action.action).toBe("verify_work");
    expect(parsed?.history_limits).toEqual(["reviews_bounded"]);
    expect(parsed).not.toHaveProperty("as_of");
    expect(parsed).not.toHaveProperty("source_revision");
  });

  it("parses the optional served Story envelope and its freshness revision", () => {
    const parsed = parseTodoJourney({
      ...response,
      story: {
        task: { id: "task-1", title_known: true, evidence: [] },
        current: { status: "working", delivery_state: "unknown", evidence: [] },
        next_action: { action: "monitor_running", reason: "agent_running", age_seconds: 0 },
        criteria_known: true,
        criteria: [],
        blockers_known: true,
        blockers: [],
        pending_decision_known: true,
        pending_decision: null,
        prior_decisions_known: true,
        prior_decisions: [],
        as_of: "2026-12-24T12:00:00Z",
        source_revision: "served-revision-42",
        history_limits: [],
      },
    });
    expect(parsed?.story).toMatchObject({ as_of: "2026-12-24T12:00:00Z", source_revision: "served-revision-42" });
  });

  it("drops malformed events but retains readable history", () => {
    const parsed = parseTodoJourney({ ...response, events: [{ code: "missing-id" }, response.events[0]] });
    expect(parsed?.events).toHaveLength(1);
    expect(parsed?.count).toBe(1);
  });

  it("rejects an invalid envelope instead of treating it as empty history", () => {
    expect(parseTodoJourney({})).toBeUndefined();
    expect(parseTodoJourney({ ...response, next_action: undefined })).toBeUndefined();
  });

  it("reads the canonical task twin with its legacy fallback seam", async () => {
    const controller = new AbortController();
    vi.mocked(apiTaskTwin).mockResolvedValue(response);
    await expect(fetchTodoJourney("task 1", "team", controller.signal)).resolves.toMatchObject({ todo_id: "task-1" });
    expect(apiTaskTwin).toHaveBeenCalledWith("/tasks/task%201/journey", "/todos/task%201/journey", expect.objectContaining({ signal: controller.signal, lane: "background" }));
  });

  it("distinguishes an unavailable route from a retryable service failure", async () => {
    vi.mocked(apiTaskTwin).mockRejectedValueOnce(new ApiError(404, "Not Found", { error: "Not Found" }));
    await expect(fetchTodoJourney("task-1")).resolves.toBeNull();
    vi.mocked(apiTaskTwin).mockRejectedValueOnce(new ApiError(503, "Unavailable", { error: "Unavailable" }));
    await expect(fetchTodoJourney("task-1")).rejects.toMatchObject({ status: 503 });
  });
});
