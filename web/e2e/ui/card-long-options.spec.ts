import type { Page } from "@playwright/test";
import { AGENT_ID, AGENT_SESSION, AT, expect, MACHINE, MAIN_SESSION, test, type OpenAppFn } from "./fixtures/mock-hub";

// What a waiting card offers is what the user decides on: a long option wraps and is read whole, a path or a word with
// no space in it too. Real layout only: jsdom has none.

const LONG = [
  "Move over step by step (several changes, nothing breaks): first the design tokens, then page after page, then remove the old styles",
  "一次全部换完：在独立分支里接入新的设计系统并逐页替换，完成以后整体切换，中间不发布任何一半的页面",
  "Keep /workspace/example/packages/design-system/src/components/navigation/DashboardSidebar.module.css",
  "x".repeat(90),
];
const options = LONG.map((label) => ({ label }));
const described = LONG.map((label) => ({ label, description: "What is done stays usable, what is not stays as it was. /workspace/example/packages/design-system/src/index.css" }));
const CARDS: Record<string, Record<string, unknown>> = {
  "a question": { kind: "question", tool_name: "AskUserQuestion", questions: [{ question: "How should it move over?", options }, { question: "When?", options: [{ label: "Now" }] }] },
  "a question with descriptions": { kind: "question", tool_name: "AskUserQuestion", questions: [{ question: "How should it move over?", options: described }] },
  "a question with several answers": { kind: "question", tool_name: "AskUserQuestion", questions: [{ question: "Which parts?", multi_select: true, options }] },
  "a terminal dialog": { kind: "screen", dialog: { question: "Go on?", options: LONG.map((label, i) => ({ key: String(i + 1), label, detail: LONG[3] })) } },
  "a form": { kind: "elicitation", mcp_server_name: "example-mcp", elicitation: { mode: "form", message: "Fill in", requested_schema: { type: "object", properties: { way: { type: "string", title: LONG[3], enum: ["a", "b"], enumNames: [LONG[2], LONG[3]] } } } } },
};

const pane = (id: string, sid: string) => ({ kind: "pane", id, target: { mid: MACHINE.id, sid } });
const THREE_PANES = JSON.stringify({ layout: { kind: "split", id: "r", direction: "horizontal", sizes: [34, 33, 33], children: [pane("p1", "s2"), pane("p2", AGENT_ID), pane("p3", "s3")] }, focusedPaneId: "p2", activePreset: "cols-3" });

async function openCard(openApp: OpenAppFn, name: string, at: number | "split"): Promise<Page> {
  const session = { ...AGENT_SESSION, state: "needs_you", status: "blocked", pending_interactions: 1 };
  const card = { id: "ix_long", machine_id: MACHINE.id, session_id: AGENT_ID, agent: "claude", created_at: AT, ...CARDS[name] };
  const page = await openApp({
    path: "/settings?tab=appearance", viewport: at === "split" ? { width: 1600, height: 875 } : { width: at, height: 860 },
    storage: at === "split" ? { "persona.splitStage.v1": THREE_PANES } : {},
    api: ({ path }) => path === "/interactions" ? { body: { interactions: [card] } }
      : path === "/sessions" ? { body: { sessions: [MAIN_SESSION, session, ...["s2", "s3"].map((id) => ({ ...AGENT_SESSION, session_id: id, title: id }))] } }
      : path === `/sessions/${MACHINE.id}/${AGENT_ID}` ? { body: { session } } : undefined,
  });
  await page.goto(at === "split" ? "/split" : `/s/${MACHINE.id}/${AGENT_ID}`);
  return page;
}

for (const at of [360, 400, 560, "split"] as const) {
  for (const name of Object.keys(CARDS)) {
    test(`${name}: every long option is inside its button, ${at === "split" ? "in one of three panes" : `on a page ${at} px wide`}`, async ({ openApp }) => {
      const page = await openCard(openApp, name, at);
      const buttons = page.locator("[data-pending-card] [data-tap-answer]");
      await expect(buttons).toHaveCount(name === "a form" ? 2 : LONG.length);
      // by how much each option's words pass their button, and whether anything cuts them
      const outside = await buttons.evaluateAll((all) => all.flatMap((button) => {
        const box = button.getBoundingClientRect(), words = document.createRange();
        words.selectNodeContents(button);
        const right = Math.max(...[...words.getClientRects()].map((r) => r.right));
        const cut = [...button.querySelectorAll("*")].some((el) => getComputedStyle(el).textOverflow === "ellipsis" && el.scrollWidth > el.clientWidth);
        return right > box.right + 0.5 || cut ? [`${button.textContent!.slice(0, 30)}: ${Math.round(right - box.right)} px`] : [];
      }));
      expect(outside).toEqual([]);
    });
  }
}

test("a long option's digit and box stay beside its first line", async ({ openApp }) => {
  const page = await openCard(openApp, "a question with several answers", 360);
  const card = page.locator("[data-pending-card]"), first = card.locator("[data-tap-answer]").first();
  await expect(first).toBeVisible();
  // the digits show while the card has the keyboard
  await card.focus();
  await expect(first.locator("[data-key-hint]")).toBeVisible();
  const { lines, off } = await first.evaluate((button) => {
    const label = [...button.querySelectorAll("span:not([data-key-hint])")].find((s) => s.childNodes[0]?.nodeType === Node.TEXT_NODE)!, words = document.createRange();
    words.selectNodeContents(label);
    const rows = [...words.getClientRects()], middle = (r: DOMRect) => r.y + r.height / 2;
    const marks = [button.querySelector("[data-key-hint]")!, button.querySelector("svg")!.parentElement!];
    return { lines: new Set(rows.map((r) => Math.round(r.top))).size, off: marks.map((m) => Math.abs(middle(m.getBoundingClientRect()) - middle(rows[0]!))) };
  });
  expect(lines).toBeGreaterThan(1);
  for (const px of off) expect(px).toBeLessThan(2);
});
