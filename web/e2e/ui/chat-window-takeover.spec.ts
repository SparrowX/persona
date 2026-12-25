import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AGENT_ID, AT, MACHINE, MAIN_ID, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// A chat's rows are drawn whole up to 23 of them and as a window from 24 on. Someone reading further up keeps their
// place when that changes. Safari's engine, on a computer that has it:
// PERSONA_UI_E2E_BROWSER=webkit npx playwright test e2e/ui/chat-window-takeover.spec.ts

type Row = Item & { ts: string };
const TURNS = 60, READ = 45; // the newest page and two older ones: turns 39 to 60, 22 rows

const items = (turns: number, chat = ""): Row[] => Array.from({ length: turns }, (_, index): Row[] => {
  const turn = index + 1, at = (second: number) => new Date(Date.parse(AT) + (turn * 60 + second) * 1000).toISOString();
  return [
    { id: `${chat}u${turn}#0`, seq: index * 2 + 1, ts: at(0), role: "user", kind: "text", text: `Question ${turn}: what does this step do?` },
    { id: `${chat}a${turn}#0`, seq: index * 2 + 2, ts: at(20), role: "assistant", kind: "text", text: `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(6)}` },
  ];
}).flat();

/** Brings a question 120 px under the view's top, paging up until it is there. */
async function readUpTo(page: Page, turn: number) {
  await expect.poll(() => page.evaluate((question) => {
    const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
    if (row) view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - 120;
    else view.scrollTop = Math.max(0, view.scrollTop - 500);
    return row ? Math.round(row.getBoundingClientRect().top - view.getBoundingClientRect().top) : null;
  }, `Question ${turn}:`), { intervals: [80], timeout: 20_000 }).toBe(120);
  await page.waitForTimeout(500);
}

/** Opens the chat and reads up to `READ`. The newest page is two turns, older ones ten. `warm`: another chat was a window
 *  before, so the window's code is there and takes over at once, with no rows drawn whole while it loads. */
async function openReading(openApp: OpenAppFn, warm = false) {
  const hub = { all: items(TURNS), older: 0 }, other = items(TURNS, "other-");
  let send: ((message: Record<string, unknown>) => void) | undefined;
  const chat = `/persona/${MAIN_ID}`;
  const page = await openApp({
    path: warm ? `/s/${MACHINE.id}/${AGENT_ID}` : chat, viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      const query = new URLSearchParams(search), main = path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`;
      if (!main && path !== `/sessions/${MACHINE.id}/${AGENT_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const before = Number(query.get("before_seq") ?? Infinity), older = Number.isFinite(before);
      if (older) hub.older++;
      const range = (main ? hub.all : other).filter((item) => item.seq < before);
      const first = range.filter((item) => item.role === "user").at(older ? -10 : -2)?.seq ?? 1;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: main ? "one" : "other", from_seq: first - 1, to_seq: shown.at(-1)?.seq ?? 0, has_more: shown.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${TURNS}.`);
  await expect.poll(() => Boolean(send)).toBe(true);
  if (warm) {
    await readUpTo(page, 30);
    await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
    await page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, chat);
    await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
    await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${TURNS}.`);
  }
  await readUpTo(page, READ);
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
  /** One more message at the end, told by the socket. */
  const say = (role: Item["role"], text: string) => {
    const last = hub.all.at(-1)!, next: Row = { id: `said-${last.seq}#0`, seq: last.seq + 1, role, kind: "text", text, ts: new Date(Date.parse(last.ts) + 1000).toISOString() };
    hub.all = [...hub.all, next];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "one", from_seq: last.seq, to_seq: next.seq, items: [next] });
  };
  return { page, hub, say };
}

/** How far the question being read is under the view's top. */
const place = (page: Page) => page.evaluate((question) => {
  const view = document.querySelector("[data-chat-scroll]")!;
  const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
  return row ? row.getBoundingClientRect().top - view.getBoundingClientRect().top : NaN;
}, `Question ${READ}:`);
const takenOver = async (page: Page) => {
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
  await page.waitForTimeout(700); // the rows are measured
};

test("new questions at the end", async ({ openApp }) => {
  const { page, say } = await openReading(openApp), before = await place(page);
  for (const turn of [1, 2]) {
    say("user", `Question ${TURNS + turn}: and this?`);
    await page.waitForTimeout(100);
  }
  await takenOver(page);
  expect(Math.abs(await place(page) - before)).toBeLessThanOrEqual(2);
});

for (const warm of [false, true]) test(`an older page while reading up${warm ? ", with the window's code loaded before" : ""}`, async ({ openApp }) => {
  const { page, hub } = await openReading(openApp, warm), before = await place(page), asked = hub.older;
  const up = await page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop) - 200; // near the top, not at it
  await page.mouse.move(500, 300);
  await page.mouse.wheel(0, -up);
  await expect.poll(() => hub.older).toBeGreaterThan(asked);
  await takenOver(page);
  expect(Math.abs(await place(page) - before - up)).toBeLessThanOrEqual(2);
});

test("older pages one after another, for the search", async ({ openApp }) => {
  const { page, hub } = await openReading(openApp), before = await place(page);
  await page.locator("header").getByRole("button", { name: /more/i }).last().click();
  await page.getByRole("menuitem", { name: "Search in chat" }).click();
  await page.locator("[data-chat-search] input").fill("no such words");
  await expect(page.locator("[data-chat-search]")).toContainText("0 matches");
  await page.getByRole("button", { name: "Load earlier and keep searching" }).click();
  await expect.poll(() => hub.older).toBe(6);
  await takenOver(page);
  expect(Math.abs(await place(page) - before)).toBeLessThanOrEqual(2);
});
