import { AT, expect, MACHINE, MAIN_ID, test } from "./fixtures/mock-hub";

// Mermaid measures its labels in a hidden frame (src/lib/mermaid-frame.ts). When the app's stylesheet gets into that
// frame, its Reduce Motion rule delays every size change by a transition, and nodes end up about 1,000 px apart. Only the
// built app can show it: the bundler decides which stylesheets come with the lazy Mermaid import.

const STEPS = ["准备茶具和茶叶", "烧一壶山泉水煮开", "用热水温杯洗壶", "放入适量茶叶", "第一次注水洗茶后倒掉", "再次注水等待三十秒", "把茶汤倒进公道杯里分匀", "趁热慢慢品茶"]; // i18n-ignore
const code = ["flowchart TD", ...STEPS.map((step, i) => `  N${i}[${step}]`), ...STEPS.slice(1).map((_, i) => `  N${i} --> N${i + 1}`)].join("\n");

for (const reducedMotion of ["reduce", "no-preference"] as const) {
  test(`a tall flowchart keeps its nodes close together (motion: ${reducedMotion})`, async ({ openApp }) => {
    const items = [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "How do I make tea?", ts: AT },
      { id: "a1", seq: 2, role: "assistant", kind: "text", text: `\`\`\`mermaid\n${code}\n\`\`\``, ts: AT },
    ];
    const page = await openApp({
      reducedMotion,
      path: `/persona/${MAIN_ID}`,
      apiOverride: (path) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { items, has_more: false } : undefined,
    });
    const nodes = page.locator("[data-mermaid-diagram] svg .node");
    await expect(nodes).toHaveCount(STEPS.length);
    const boxes = await nodes.evaluateAll((all) => all.map((node) => {
      const { top, bottom, height } = node.getBoundingClientRect();
      return { top, bottom, height };
    }).sort((a, b) => a.top - b.top));
    for (const [i, box] of boxes.slice(1).entries()) {
      const above = boxes[i]!;
      expect(box.top - above.bottom, `gap under node ${i + 1}`).toBeGreaterThan(0);
      expect(box.top - above.bottom, `gap under node ${i + 1}`).toBeLessThan(above.height * 3);
    }
  });
}
