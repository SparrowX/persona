import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// The hub names a chat's history anew while the reader is far above its newest page: only the end changed, so the rows
// they read stay where they are, opened as they were (docs/web/web.md). Safari's engine, on a computer
// that has it: PERSONA_UI_E2E_BROWSER=webkit npx playwright test e2e/ui/chat-history-rewrite.spec.ts

type Row = Item & { ts: string };
const items = (turns: number, after = 0): Row[] => {
  const out: Row[] = [];
  for (let turn = 1; turn <= turns; turn++) {
    const add = (second: number, item: Omit<Item, "seq" | "ts">) => out.push({ ...item, seq: after + out.length + 1, ts: new Date(Date.parse(AT) + (turn * 60 + second) * 1000).toISOString() });
    add(0, { id: `u${turn}#0`, role: "user", kind: "text", text: `Question ${turn}: what does this step do?` });
    add(2, { id: `t${turn}#0`, role: "assistant", kind: "thinking", text: `Thinking about step ${turn}. `.repeat(12) });
    for (const part of [1, 2]) {
      add(3 + part, { id: `c${turn}-${part}#0`, role: "assistant", kind: "tool_use", tool_use_id: `call-${turn}-${part}`, tool_name: "Bash", tool_input: { command: `echo step ${turn} part ${part}` } });
      add(4 + part, { id: `r${turn}-${part}#0`, role: "user", kind: "tool_result", tool_use_id: `call-${turn}-${part}`, text: `output ${turn}.${part}` });
    }
    add(20, { id: `a${turn}#0`, role: "assistant", kind: "text", text: `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(6)}` });
  }
  return out;
};

/** The chat over a hub that pages as the real one does: the newest two turns, then ten at a time. */
async function openChat(openApp: OpenAppFn, turns: number) {
  const hub = { all: items(turns), history: "first", reads: [] as string[] };
  let send: ((message: Record<string, unknown>) => void) | undefined;
  const page = await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return undefined;
      const query = new URLSearchParams(search);
      if (query.get("user_inputs") === "1") return undefined;
      const before = Number(query.get("before_seq") ?? Infinity);
      hub.reads.push(Number.isFinite(before) ? "older" : "newest");
      const range = hub.all.filter((item) => item.seq < before);
      const starts = range.filter((item) => item.kind === "text" && item.role === "user");
      const first = starts.at(Number.isFinite(before) ? -10 : -2)?.seq ?? range[0]?.seq ?? 0;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: hub.history, from_seq: first - 1, to_seq: shown.at(-1)?.seq ?? 0, has_more: shown.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${turns}.`);
  await expect.poll(() => Boolean(send)).toBe(true);
  // A short chat pages up by itself first: wait until it asks for nothing more. Safari's engine sometimes rests a few
  // hundred px above the end then, a fault of its own; these tests start at the end.
  let asked = -1;
  await expect.poll(async () => {
    const before = asked;
    asked = hub.reads.length;
    await page.evaluate(() => { const view = document.querySelector("[data-chat-scroll]")!; view.scrollTop = view.scrollHeight; });
    return before === asked && await toEnd(page) <= 2;
  }, { intervals: [400] }).toBe(true);
  /** One more line at the end, told by the socket. */
  const say = (text: string) => {
    const last = hub.all.at(-1)!;
    const next: Row = { id: `said-${last.seq}#0`, seq: last.seq + 1, role: "assistant", kind: "text", text, ts: new Date(Date.parse(last.ts) + 1000).toISOString() };
    hub.all = [...hub.all, next];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: hub.history, from_seq: last.seq, to_seq: next.seq, items: [next] });
  };
  /** The history under a new name with `next` in it, told by the socket. */
  const rewrite = async (next: Row[]) => {
    hub.all = next;
    hub.history = "second";
    hub.reads = [];
    const last = next.at(-1)!;
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "second", from_seq: last.seq - 1, to_seq: last.seq, items: [last] });
    await expect.poll(() => hub.reads.length).toBeGreaterThan(0);
    await page.waitForTimeout(500); // the page lands, its rows are measured
  };
  return { page, hub, rewrite, say };
}

/** Pages up until a question is loaded, puts it 120 px under the view's top and opens its steps and its thought. */
async function readAt(page: Page, turn: number) {
  await expect.poll(() => page.evaluate((question) => {
    const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
    if (!row) view.scrollTop = Math.max(0, view.scrollTop - 500);
    else view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - 120;
    return row ? Math.round(row.getBoundingClientRect().top - view.getBoundingClientRect().top) : null;
  }, `Question ${turn}:`), { intervals: [80], timeout: 20_000 }).toBe(120);
  const line = page.locator("[data-line]", { hasText: `Question ${turn}:` });
  await line.locator("[data-work-group] > button").first().click();
  await line.locator("[data-thinking] [role=button]").click();
  await expect(line.locator("[data-thinking] [aria-expanded=true]")).toBeVisible();
  await page.waitForTimeout(700); // the folds have run
}

/** Where a question is under the view's top, and what is open in its exchange. */
const place = (page: Page, turn: number) => page.evaluate((question) => {
  const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
  const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
  return {
    top: row ? row.getBoundingClientRect().top - view.getBoundingClientRect().top : null,
    open: [...(row?.closest("[data-line]")?.querySelectorAll("[aria-expanded=true]") ?? [])].map((el) => el.textContent?.slice(0, 40)),
  };
}, `Question ${turn}:`);
const toEnd = (page: Page) => page.evaluate(() => { const v = document.querySelector("[data-chat-scroll]")!; return v.scrollHeight - v.clientHeight - v.scrollTop; });

const again = (all: Row[], turn: number) => all.map((item) => (new RegExp(`^[cra]${turn}(-|#)`).test(item.id)
  ? { ...item, id: `again-${item.id}`, ...(item.id === `a${turn}#0` ? { text: `Answer ${turn}, written again. Done.` } : {}) } : item));

for (const turns of [14, 40]) { // drawn whole, and as a window of rows
  test(`${turns} turns: a history whose last turn changed keeps the reader's place and what they opened`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await readAt(page, turns - 10);
    const before = await place(page, turns - 10);
    expect(before.open.length).toBeGreaterThanOrEqual(2);
    await rewrite(again(hub.all, turns));
    const after = await place(page, turns - 10);
    expect(after.open).toEqual(before.open);
    expect(Math.abs(after.top! - before.top!)).toBeLessThanOrEqual(2);
    expect(hub.reads).not.toContain("older");
    // the changed end is there once, and the turns between were not lost
    await page.locator("[data-jump-pill]").click();
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns}, written again.` })).toHaveCount(1);
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns}. It explains` })).toHaveCount(0);
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 1}.` })).toHaveCount(1);
  });

  test(`${turns} turns: a rewind keeps the reader's place, and ends the chat where it went back to`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await readAt(page, turns - 10);
    const before = await place(page, turns - 10);
    await rewrite(hub.all.filter((item) => item.seq <= hub.all.find((last) => last.id === `a${turns - 4}#0`)!.seq));
    const after = await place(page, turns - 10);
    expect(after.open).toEqual(before.open);
    expect(Math.abs(after.top! - before.top!)).toBeLessThanOrEqual(2);
    await page.locator("[data-jump-pill]").click();
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 4}.` })).toBeVisible();
    await expect(page.locator("[data-user-bubble]", { hasText: `Question ${turns - 3}:` })).toHaveCount(0);
  });

  test(`${turns} turns: when the reader's row is taken back, the view shows the last one left and follows from there`, async ({ openApp }) => {
    const { page, hub, rewrite, say } = await openChat(openApp, turns);
    await readAt(page, turns - 3);
    await rewrite(hub.all.filter((item) => item.seq <= hub.all.find((last) => last.id === `a${turns - 5}#0`)!.seq));
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 5}.` })).toBeInViewport();
    await expect(page.locator("[data-jump-pill]")).toHaveCount(0);
    say(`The next words. ${"They go on for a while. ".repeat(60)}`);
    await expect(page.locator("[data-answer]", { hasText: "The next words." })).toBeInViewport();
    await expect.poll(() => toEnd(page)).toBeLessThanOrEqual(2);
  });

  test(`${turns} turns: someone who stopped just above the end is not taken along by what comes next`, async ({ openApp }) => {
    const { page, hub, rewrite, say } = await openChat(openApp, turns);
    await page.evaluate(() => {
      const view = document.querySelector("[data-chat-scroll]")!;
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      view.scrollTop -= 40;
    });
    await page.waitForTimeout(200);
    const before = await place(page, turns);
    await rewrite(again(hub.all, turns)); // the last answer comes back shorter: the end is in view now
    say(`The next words. ${"They go on for a while. ".repeat(60)}`);
    await page.waitForTimeout(500);
    // Following would take the row up by the height of the new words. WebKit leaves it some 24 px lower, as it does
    // whenever the last answer gets shorter and then longer.
    expect((await place(page, turns)).top!).toBeGreaterThanOrEqual(before.top! - 2);
    await expect(page.locator("[data-jump-pill]")).toBeVisible();
  });

  test(`${turns} turns: at the end, the chat goes on following its newest words`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await rewrite(again(hub.all, turns));
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns}, written again.` })).toBeInViewport();
    expect(await toEnd(page)).toBeLessThanOrEqual(2);
  });
}
