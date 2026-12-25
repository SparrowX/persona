import type { Locator, Page } from "@playwright/test";
import { AT, expect, test, type MockInboxItem } from "./fixtures/mock-hub";
import { runMbtAsync, type AsyncMbtModel } from "../../src/test/mbt-engine";

// Model-based UI test for the Inbox selection state machine. Each test opens the real Persona Web app in Chromium,
// runs a deterministic seeded action sequence against the real DOM, and checks the observed toolbar, row, count and
// focus state against the reference model after every action. There are no fixed sleeps: every wait is a web-first
// assertion or a poll on the observed DOM state.

const ITEMS: MockInboxItem[] = [
  ...["github-1", "github-2"].map((id, i) => ({
    id,
    source: "github",
    kind: "pr",
    account: "github",
    account_name: "GitHub",
    title: `Pull request follow-up ${i + 1}`,
    preview: "Merge conflict, waiting on the checks.",
    count: 1,
    updated_at: AT,
    tier: "action" as const,
    version: `v-${id}`,
  })),
  {
    id: "lark-1",
    source: "lark",
    kind: "dm",
    account: "feishu",
    account_name: "Lark",
    title: "Release checklist follow-up",
    preview: "Please confirm the UI polish PR before tonight.",
    count: 1,
    updated_at: AT,
    tier: "action",
    version: "v-lark-1",
  },
];

const ITEM_IDS = ITEMS.map((item) => item.id);

type InboxAction =
  | { kind: "toggle_mode" }
  | { kind: "pick"; id: string }
  | { kind: "select_all" }
  | { kind: "escape" };

interface InboxState {
  selecting: boolean;
  picked: string[];
}

interface InboxObserved {
  barVisible: boolean;
  selectButtonText: string | null;
  selectAllLabel: string | null;
  countText: string | null;
  markDoneDisabled: boolean | null;
  rows: Record<string, { picked: boolean; checkbox: string | null; link: boolean }>;
  focus: string;
}

function nextInboxState(state: InboxState, action: InboxAction): InboxState {
  switch (action.kind) {
    case "toggle_mode":
      return state.selecting ? { selecting: false, picked: [] } : { selecting: true, picked: [] };
    case "escape":
      return state.selecting ? { selecting: false, picked: [] } : state;
    case "pick": {
      if (!state.selecting) return state;
      const picked = state.picked.includes(action.id)
        ? state.picked.filter((id) => id !== action.id)
        : [...state.picked, action.id];
      return { selecting: true, picked: picked.sort() };
    }
    case "select_all": {
      if (!state.selecting) return state;
      const allChosen = ITEM_IDS.every((id) => state.picked.includes(id));
      return { selecting: true, picked: allChosen ? [] : [...ITEM_IDS] };
    }
  }
}

function expectedFocus(state: InboxState, action: InboxAction): string {
  if (action.kind === "pick" && state.selecting) return `checkbox:${action.id}`;
  if (action.kind === "select_all" && state.selecting) return "select-all";
  return "select-button";
}

function expectedObserved(state: InboxState, action: InboxAction): InboxObserved {
  const allChosen = ITEM_IDS.every((id) => state.picked.includes(id));
  const rows: InboxObserved["rows"] = {};
  for (const id of ITEM_IDS) {
    const picked = state.selecting && state.picked.includes(id);
    rows[id] = {
      picked,
      checkbox: state.selecting ? String(picked) : null,
      link: !state.selecting,
    };
  }
  return {
    barVisible: state.selecting,
    selectButtonText: state.selecting ? "Done" : "Select",
    selectAllLabel: state.selecting ? (allChosen ? "Deselect all" : "Select all") : null,
    countText: state.selecting ? `${state.picked.length} selected` : null,
    markDoneDisabled: state.selecting ? state.picked.length === 0 : null,
    rows,
    focus: expectedFocus(state, action),
  };
}

async function observe(page: Page): Promise<InboxObserved> {
  return page.evaluate((ids) => {
    const text = (el: Element | null): string | null => (el ? (el.textContent ?? "").trim() : null);
    const bar = document.querySelector("[data-pick-bar]");
    const buttons = [...document.querySelectorAll("button")];
    const selectButton = buttons.find((button) => ["Select", "Done"].includes(text(button) ?? "")) ?? null;
    const barButtons = bar ? [...bar.querySelectorAll("button")] : [];
    const selectAll = barButtons.find((button) => ["Select all", "Deselect all"].includes(text(button) ?? "")) ?? null;
    const count = bar ? bar.querySelector('[aria-live="polite"]') : null;
    const markDone = barButtons.find((button) => text(button) === "Mark as done") ?? null;
    const rows: Record<string, { picked: boolean; checkbox: string | null; link: boolean }> = {};
    for (const id of ids) {
      const row = document.querySelector(`[data-item="${id}"]`);
      const checkbox = row?.querySelector('[role="checkbox"]') ?? null;
      rows[id] = {
        picked: Boolean(row?.hasAttribute("data-picked")),
        checkbox: checkbox ? checkbox.getAttribute("aria-checked") : null,
        link: Boolean(row?.querySelector("a")),
      };
    }
    const active = document.activeElement;
    let focus = "none";
    if (active && active !== document.body) {
      const activeText = text(active);
      if (active.getAttribute("role") === "checkbox") {
        const row = active.closest("[data-item]");
        focus = row ? `checkbox:${row.getAttribute("data-item")}` : "checkbox";
      } else if (activeText === "Select" || activeText === "Done") {
        focus = "select-button";
      } else if (activeText === "Select all" || activeText === "Deselect all") {
        focus = "select-all";
      } else if (activeText === "Mark as done") {
        focus = "mark-done";
      } else {
        focus = `${active.tagName.toLowerCase()}:${(activeText ?? "").slice(0, 20)}`;
      }
    }
    return {
      barVisible: Boolean(bar),
      selectButtonText: text(selectButton),
      selectAllLabel: text(selectAll),
      countText: text(count),
      markDoneDisabled: markDone ? (markDone as HTMLButtonElement).disabled : null,
      rows,
      focus,
    };
  }, ITEM_IDS);
}

function compareObserved(observed: InboxObserved, expected: InboxObserved): string[] {
  const problems: string[] = [];
  for (const key of ["barVisible", "selectButtonText", "selectAllLabel", "countText", "markDoneDisabled", "focus"] as const) {
    if (observed[key] !== expected[key]) {
      problems.push(`${key}: observed ${JSON.stringify(observed[key])} expected ${JSON.stringify(expected[key])}`);
    }
  }
  for (const id of ITEM_IDS) {
    const actual = observed.rows[id];
    const want = expected.rows[id];
    if (!actual || !want) {
      problems.push(`row ${id}: missing observation`);
      continue;
    }
    for (const field of ["picked", "checkbox", "link"] as const) {
      if (actual[field] !== want[field]) {
        problems.push(`row ${id} ${field}: observed ${JSON.stringify(actual[field])} expected ${JSON.stringify(want[field])}`);
      }
    }
  }
  return problems;
}

async function focused(locator: Locator): Promise<boolean> {
  return locator.evaluate((el) => el === document.activeElement);
}

// Reach the row checkbox through real Tab navigation (no test-side .focus()), starting from wherever the previous
// user action left focus. The direction follows DOM order: header Select button -> row checkboxes -> toolbar buttons.
async function tabToCheckbox(page: Page, targetId: string): Promise<Locator> {
  const target = page.locator(`[data-item="${targetId}"] [role="checkbox"]`);
  await expect(target).toBeVisible();
  const current = await observe(page);
  let direction: "Tab" | "Shift+Tab" = "Tab";
  if (current.focus.startsWith("checkbox:")) {
    const currentId = current.focus.slice("checkbox:".length);
    if (ITEM_IDS.indexOf(targetId) < ITEM_IDS.indexOf(currentId)) direction = "Shift+Tab";
  } else if (current.focus === "select-all" || current.focus === "mark-done") {
    direction = "Shift+Tab";
  }
  for (let presses = 0; presses < 80; presses++) {
    if (await focused(target)) return target;
    await page.keyboard.press(direction);
  }
  throw new Error(`mbt: keyboard navigation (${direction}) did not reach checkbox ${targetId}`);
}

function createInboxModel(page: Page): AsyncMbtModel<InboxState, InboxAction, InboxObserved> {
  return {
    name: "inbox-selection",
    initial: () => ({ selecting: false, picked: [] }),
    actions: (state) =>
      state.selecting
        ? [
            { kind: "toggle_mode" },
            ...ITEM_IDS.map((id): InboxAction => ({ kind: "pick", id })),
            { kind: "select_all" },
            { kind: "escape" },
          ]
        : [{ kind: "toggle_mode" }],
    step: async (state, action) => {
      const next = nextInboxState(state, action);
      const expected = expectedObserved(next, action);
      const selectButton = page.getByRole("button", { name: state.selecting ? "Done" : "Select", exact: true });
      switch (action.kind) {
        case "toggle_mode": {
          await selectButton.click();
          await expect(page.getByRole("button", { name: next.selecting ? "Done" : "Select", exact: true })).toBeVisible();
          break;
        }
        case "pick": {
          const checkbox = await tabToCheckbox(page, action.id);
          await page.keyboard.press("Space");
          await expect(checkbox).toHaveAttribute("aria-checked", expected.rows[action.id]!.checkbox!);
          break;
        }
        case "select_all": {
          const bar = page.getByRole("toolbar", { name: "Selected items" });
          const before = ITEM_IDS.every((id) => state.picked.includes(id)) ? "Deselect all" : "Select all";
          await bar.getByRole("button", { name: before, exact: true }).click();
          await expect(bar.getByRole("button", { name: expected.selectAllLabel!, exact: true })).toBeVisible();
          break;
        }
        case "escape": {
          await page.keyboard.press("Escape");
          await expect(page.getByRole("toolbar", { name: "Selected items" })).toHaveCount(0);
          await expect(page.getByRole("button", { name: "Select", exact: true })).toBeVisible();
          break;
        }
      }
      await expect.poll(async () => (await observe(page)).focus).toBe(expected.focus);
      const observed = await observe(page);
      return { state: next, observed };
    },
    reference: (state, action) => expectedObserved(nextInboxState(state, action), action),
    invariants: ({ stateBefore, stateAfter, action, observed, expected }) => {
      const problems = expected ? compareObserved(observed, expected) : [];
      if (!stateAfter.selecting && stateAfter.picked.length > 0) problems.push("leaving selection mode must clear picked rows");
      if (action.kind === "select_all" && stateBefore.selecting) {
        const beforeAll = ITEM_IDS.every((id) => stateBefore.picked.includes(id));
        const afterAll = ITEM_IDS.every((id) => stateAfter.picked.includes(id));
        if (beforeAll ? stateAfter.picked.length !== 0 : !afterAll) {
          problems.push("select_all must toggle between all rows and none");
        }
      }
      if (action.kind === "pick" && observed.rows[action.id]?.picked !== !stateBefore.picked.includes(action.id)) {
        problems.push("picking a row must toggle its data-picked state");
      }
      return problems;
    },
  };
}

// Seeds chosen so every 14-step trace exercises toggle_mode, pick, select_all and escape.
const SEEDS = [4101, 4102, 4103, 4104] as const;
const STEPS = 14;

for (const seed of SEEDS) {
  test(`Inbox selection follows the reference model (seed ${seed})`, async ({ openApp }) => {
    const page = await openApp({
      path: "/inbox",
      viewport: { width: 1280, height: 800 },
      features: ["tasks_contracts_v1", "tasks_inbox_v1"],
      inboxItems: ITEMS,
    });
    for (const item of ITEMS) {
      await expect(page.locator(`[data-item="${item.id}"]`)).toBeVisible();
    }
    await expect(page.getByRole("button", { name: "Select", exact: true })).toBeVisible();
    await expect(page.getByRole("toolbar", { name: "Selected items" })).toHaveCount(0);

    const result = await runMbtAsync(createInboxModel(page), seed, { steps: STEPS });
    expect(result.violation, result.violation?.message).toBeUndefined();
    expect(result.ok).toBe(true);
    expect(result.steps).toHaveLength(STEPS);

    const kinds = new Set(result.steps.map((step) => step.action.kind));
    expect([...kinds].sort()).toEqual(["escape", "pick", "select_all", "toggle_mode"]);
  });
}
