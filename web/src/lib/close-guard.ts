import type { Todo } from "./todos";

/** What the hub says must be settled before the task can be marked done. */
export function closeGuardOf(todo: Todo) {
  return todo.close_guard ?? todo.view?.close_guard;
}

export function closeGuardMessageKey(code: string): string {
  switch (code) {
    case "outside_decision_pending":
      return "assistant-taskpanel.close_guard_outside_decision";
    case "investigation_review_required":
      return "assistant-taskpanel.close_guard_investigation_review";
    case "investigation_findings_open":
      return "assistant-taskpanel.close_guard_investigation_findings";
    case "investigation_handoff_open":
      return "assistant-taskpanel.close_guard_investigation_handoff";
    default:
      return "assistant-taskpanel.close_guard_generic";
  }
}
