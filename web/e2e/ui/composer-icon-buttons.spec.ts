import { AGENT_ID, AGENT_SESSION, expect, MACHINE, MAIN_ID, MAIN_SESSION, test, type OpenAppFn } from "./fixtures/mock-hub";

// A composer button with only its icon left is a circle, whatever words it carried in a wider composer, and the row of
// them stays inside the composer. Real layout only: jsdom has neither container queries nor a layout.

const OWNER = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
const PERMISSION = "core/composer.permission-mode", METER = "core/composer.context-meter", WORKSPACE = "core/composer.status-workspace", FOLLOW_UP = "core/composer.follow-up-mode", DICTATION = "module/voice/dictation";
const PLACED = ["core/composer.open-attachments", PERMISSION, "core/composer.attach-plan", "core/composer.reference-skill", METER, WORKSPACE, FOLLOW_UP, DICTATION, "core/composer.model"];

const FEW = ["core/composer.open-attachments", PERMISSION, FOLLOW_UP, "core/composer.model"];

/** The buttons in the toolbar's own row, on a wide page and on a phone. */
function placements(placed: string[]) {
  const bucket = (scope: string, entries: string[]) => ({
    scope, region_id: "core/composer.actions", limit: 12,
    entries: entries.map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] }, ...(id === METER || id === WORKSPACE ? { slot: "in-composer-right" } : {}) })),
  });
  const chosen = [bucket("web:regular", placed), bucket("web:compact", placed)];
  return { layout: { owner: OWNER, revision: "m1", baseline: [], overrides: chosen }, recommendation: { digest: "mock", baseline: [bucket("global", placed)] }, effective: chosen };
}

const session = {
  ...AGENT_SESSION, state: "working", status: "working", model: "claude-opus-5-6", effort: "high", permission_mode: "bypassPermissions", bypass_available: true,
  capabilities: { steer: true, interject: true, send: true, interrupt: true, approve: true, read: true, permission_modes: ["default", "acceptEdits", "plan", "auto", "bypassPermissions"] },
  context_tokens: 60_000, context_window: 200_000, cwd: "/demo/project", repo_root: "/demo/project",
};

/** The session's page with the buttons `placed`, a turn running and a draft written, its composer `width` px wide. */
async function crowded(openApp: OpenAppFn, width: number, viewport = { width: 1280, height: 720 }, placed = PLACED) {
  const page = await openApp({
    path: "/settings?tab=appearance", viewport,
    features: ["voice_dictation", "ui_placements_v1", "ui_placements_entry_presentation_v1"], hello: { ui_placements_owner: OWNER },
    api: ({ path }) => path === "/navigation/placements" ? { body: placements(placed) }
      // the account's own choice of queue or steer, which the follow-up button shows
      : path === "/assistant" ? { body: { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [], interject_background: false } }
      : path === "/sessions" ? { body: { sessions: [MAIN_SESSION, session] } }
      : path === `/sessions/${MACHINE.id}/${AGENT_ID}` ? { body: { session } } : undefined,
  });
  await page.goto(`/s/${MACHINE.id}/${AGENT_ID}`);
  await page.addStyleTag({ content: `[class*="@container/composer"] { width: ${width}px !important; max-width: none !important; }` });
  const input = page.locator("[data-composer-input]"), folded = page.locator("[data-composer-collapsed-bar]");
  // a phone starts with the composer folded: its input is in the page, not on the screen
  await input.or(folded).filter({ visible: true }).first().waitFor();
  if (!await input.isVisible()) await folded.click();
  await input.click();
  await input.fill("Next");
  const toolbar = page.locator("[data-composer-toolbar]");
  // some buttons' code loads after the row: with fewer of them it is laid out another way (a phone has no voice button)
  for (const id of placed) if (id !== DICTATION) await expect(toolbar.locator(`[data-ui-placement="${id}"]`), id).toBeVisible();
  return toolbar;
}

// 560: the permission's words are gone. 400: so are the workspace's, the meter's number and the follow-up's word.
for (const { width, bare } of [{ width: 560, bare: [PERMISSION] }, { width: 400, bare: [PERMISSION, METER, WORKSPACE, FOLLOW_UP] }]) {
  test(`the composer's icon-only buttons are round when it is ${width} px wide`, async ({ openApp }) => {
    const toolbar = await crowded(openApp, width);
    for (const id of bare) await expect(toolbar.locator(`[data-ui-placement="${id}"]`), id).toBeVisible();

    const buttons = await toolbar.locator("button").evaluateAll((all) => (all as HTMLElement[]).filter((b) => b.getClientRects().length > 0 && !b.innerText.trim()).map((b) => {
      const box = b.getBoundingClientRect(), icon = [...b.querySelectorAll("svg")].map((s) => s.getBoundingClientRect()).find((r) => r.width > 0);
      return {
        name: b.dataset.uiPlacement ?? b.getAttribute("aria-label") ?? "", wider: Math.round(box.width - box.height),
        offCentre: icon ? Math.round(Math.abs(icon.x + icon.width / 2 - box.x - box.width / 2)) : 0,
      };
    // the model's button keeps two symbols, the engine's and the arrow
    }).filter((b) => b.name !== "core/composer.model"));
    expect(buttons.map((b) => b.name)).toEqual(expect.arrayContaining(bare));
    expect(buttons.filter((b) => b.wider !== 0 || b.offCentre !== 0)).toEqual([]);
  });
}

// A 375 px phone's composer is 343 px wide. Fingers get wider gaps than a mouse, and no voice button. At 440 the meter's
// number and the follow-up's word are back.
for (const touch of [false, true]) {
  test.describe(touch ? "with a finger" : "with a mouse", () => {
    test.use({ hasTouch: touch, isMobile: touch });
    // every button placed, and a row with room, whose gaps are the widest
    for (const { width, row, placed } of [...[340, 350, 360, 440].map((width) => ({ width, row: "crowded", placed: PLACED })), { width: 360, row: "ordinary", placed: FEW }]) {
      test(`every button of ${row === "crowded" ? "a crowded" : "an ordinary"} composer stays inside it, Stop and Send whole, when it is ${width} px wide`, async ({ openApp }) => {
        const toolbar = await crowded(openApp, width, touch ? { width: 480, height: 720 } : undefined, placed);
        await expect.poll(() => toolbar.evaluate((row) => {
          const edge = row.getBoundingClientRect().right;
          return [...row.children].filter((c) => c.getBoundingClientRect().right > edge + 0.5).map((c) => c.getAttribute("data-testid") ?? c.getAttribute("data-ui-placement"));
        })).toEqual([]);
        for (const id of ["composer-stop", "composer-send"]) {
          const missed = await toolbar.getByTestId(id).evaluate((button) => {
            const box = button.getBoundingClientRect(), y = box.y + box.height / 2;
            return Array.from({ length: Math.floor(box.width) }, (_, i) => box.x + i + 0.5).filter((x) => !button.contains(document.elementFromPoint(x, y))).length;
          });
          expect(missed, `${id}: px of its width that something else takes`).toBe(0);
        }
      });
    }
  });
}
