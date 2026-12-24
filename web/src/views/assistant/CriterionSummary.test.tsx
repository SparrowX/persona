// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { initI18n } from "../../i18n";
import type { Todo } from "../../lib/todos";
import { CriterionSummary } from "./CriterionSummary";

beforeEach(() => initI18n("en"));

describe("CriterionSummary Story provenance", () => {
  it("does not render an agent-met criterion with only merged PR evidence as green verified", () => {
    const todo: Todo = {
      id: "summary-task",
      title: "Deploy",
      created_at: "2026-12-24T10:00:00Z",
      updated_at: "2026-12-24T10:00:00Z",
      supervision: {
        supervisor: "main",
        done_when: ["Deployed to production"],
        criteria: [{
          criterion: "Deployed to production",
          state: "met",
          by: "agent:m1/worker",
          artifacts: [{ kind: "pr", url: "https://example.com/pull/1", observed_state: "merged", observed_at: new Date().toISOString() }],
        }],
      },
    };
    const html = renderToStaticMarkup(<CriterionSummary todo={todo} />);
    expect(html).toContain("Reported met");
    expect(html).toContain("text-orange");
    expect(html).toContain('data-story-confidence="reported"');
    expect(html).not.toContain("text-green");
  });
});
