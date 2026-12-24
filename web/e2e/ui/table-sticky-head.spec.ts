import type { Page } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_ID, test } from "./fixtures/mock-hub";

// A tall Markdown table's header row stays at the top of the chat while the table passes under it (#40436,
// src/ui/table-head.css). Real layout only: jsdom has neither the layout nor the scroll timeline.

// Header cells never wrap, so these eight are wider than the chat's column on a desktop too.
const HEAD = [
  "Service", "Checks before a release", "How it is released", "Who is asked before the release", "State of the latest run",
  "Where the notes are kept", "Who watches it after a release", "What happens when a release fails",
];

function row(i: number) {
  return [
    `**Service ${i}** (\`team/service-${i}\`)`,
    "Unit tests, a type check and a build of the web pages",
    `\`deploy-${i}\` on the shared runner, see [the notes](https://example.com/notes/${i})`,
    "A change to stored data waits for the maintenance window",
    `Finished, run ${1000 + i}`,
    "Next to the code",
    "The person who released it",
    "The version before it comes back",
  ];
}

function table(rows: number) {
  const line = (cells: string[]) => `| ${cells.join(" | ")} |`;
  return [line(HEAD), line(HEAD.map(() => "---")), ...Array.from({ length: rows }, (_, i) => line(row(i + 1)))].join("\n");
}

const filler = (n: number) => Array(n).fill("A paragraph of ordinary words around the table, long enough to take a line or two of the chat.").join("\n\n");

/** A chat of `turns` short exchanges and one reply with the text. */
function chat(text: string, turns = 1) {
  const items: Record<string, unknown>[] = [];
  for (let i = 1; i <= turns; i++) {
    items.push({ id: `u${i}#0`, seq: i * 2 - 1, role: "user", kind: "text", text: `Question ${i}`, ts: AT });
    items.push({ id: `a${i}#0`, seq: i * 2, role: "assistant", kind: "text", text: i === Math.ceil(turns / 2) ? text : filler(3), ts: AT });
  }
  return (path: string) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { items, has_more: false } : undefined;
}

const TABLE = "[data-chat-scroll] .md-table > table";

/** `at`, once the header reads where `ok` wants it. The compositor draws the header with the scroll; what the page itself
 *  reads (its rectangles) can be a few frames behind that. */
async function settled(page: Page, past: number, ok: (read: Awaited<ReturnType<typeof at>>) => boolean, sideways = 0) {
  let read = await at(page, past, sideways);
  await expect.poll(async () => ok(read = await at(page, past, sideways))).toBe(true);
  return read;
}

/** Scrolls the chat to `past` px after the table's top edge passes the chat's, the table sideways, and reads the frame painted then. */
function at(page: Page, past: number, sideways = 0) {
  return page.evaluate(async ({ selector, past, sideways }) => {
    const frame = () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
    const chat = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const table = document.querySelector<HTMLTableElement>(selector)!;
    const read = () => table.getBoundingClientRect().top - chat.getBoundingClientRect().top;
    // a windowed chat measures its rows as they come in, so go there until it holds
    for (let i = 0; i < 20 && Math.abs(read() + past) > 1; i++) {
      chat.dispatchEvent(new WheelEvent("wheel", { deltaY: read() + past, bubbles: true }));
      chat.scrollTop += read() + past;
      await frame();
    }
    table.scrollLeft = sideways;
    await frame();
    const area = chat.getBoundingClientRect();
    const box = table.getBoundingClientRect();
    const head = table.tHead!.getBoundingClientRect();
    const cells = [...table.tHead!.rows[0]!.cells];
    const body = [...table.tBodies[0]!.rows[2]!.cells];
    const x = box.left + 40;
    return {
      tableTop: box.top - area.top,
      tableBottom: box.bottom - area.top,
      headTop: head.top - area.top,
      headBottom: head.bottom - area.top,
      headHeight: head.height,
      scrolledRight: table.scrollLeft,
      apart: Math.max(...cells.map((c, i) => Math.abs(c.getBoundingClientRect().left - body[i]!.getBoundingClientRect().left))),
      // what is drawn at the header's middle, and how solid its fill is
      top: document.elementFromPoint(x, head.top + head.height / 2)?.closest("th, td")?.tagName ?? "",
      fill: getComputedStyle(cells[0]!).backgroundColor,
      marked: table.parentElement!.hasAttribute("data-tall-table"),
      heads: table.parentElement!.querySelectorAll("thead").length,
      moving: table.tHead!.getAnimations().map((a) => a.playState).join(),
    };
  }, { selector: TABLE, past, sideways });
}

/** Pixels in the top 4px of the chat, over the table, that are not the header's own fill (its words start lower): a row
 *  showing through a gap above the header, which the rectangles do not tell. */
async function rowsAbove(page: Page) {
  const box = await page.evaluate((selector) => {
    const area = document.querySelector("[data-chat-scroll]")!.getBoundingClientRect();
    const table = document.querySelector(selector)!.getBoundingClientRect();
    return { x: Math.ceil(table.left) + 3, y: area.top, width: Math.floor(table.width) - 6, height: 4 };
  }, TABLE);
  const picture = (await page.screenshot({ clip: box })).toString("base64");
  return page.evaluate(async (data) => {
    const image = new Image();
    image.src = `data:image/png;base64,${data}`;
    await image.decode();
    const canvas = document.createElement("canvas");
    canvas.width = image.width;
    canvas.height = image.height;
    const draw = canvas.getContext("2d")!;
    draw.drawImage(image, 0, 0);
    const px = draw.getImageData(0, 0, image.width, image.height).data;
    const fill = px.length - 4;
    let other = 0;
    for (let i = 0; i < px.length; i += 4) {
      if ([0, 1, 2].reduce((sum, c) => sum + Math.abs(px[i + c]! - px[fill + c]!), 0) > 12) other++;
    }
    return other;
  }, picture);
}

for (const [name, viewport, theme, reducedMotion, turns] of [
  ["desktop, light", { width: 1280, height: 800 }, "light", "no-preference", 1],
  ["desktop, dark, a long windowed chat", { width: 1280, height: 800 }, "dark", "no-preference", 61],
  ["phone, dark, less motion", { width: 390, height: 844 }, "dark", "reduce", 1],
] as const) {
  test(`a tall table's header stays at the top of the chat until the table is through: ${name}`, async ({ openApp }) => {
    const page = await openApp({ path: `/persona/${MAIN_ID}`, theme, viewport, reducedMotion, apiOverride: chat(`${filler(4)}\n\n${table(60)}\n\n${filler(30)}`, turns) });
    if (turns > 1) {
      await page.locator("[data-chat-scroll] [data-virtual-transcript]").first().waitFor({ state: "attached" });
      // bring the middle exchange in
      await expect.poll(() => page.evaluate((selector) => {
        const chat = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
        if (document.querySelector(selector)) return true;
        chat.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
        chat.scrollTop -= 400;
        return false;
      }, TABLE), { intervals: [50] }).toBe(true);
    }
    await page.locator(TABLE).waitFor();

    // not reached yet: where it always was
    const before = await at(page, -120);
    expect(before.marked).toBe(true);
    expect(before.headTop - before.tableTop).toBeLessThanOrEqual(1);

    for (const sideways of [0, 200]) {
      const middle = await settled(page, 900, (r) => r.headTop <= 0 && r.headTop > -2, sideways);
      expect(await rowsAbove(page)).toBe(0);
      expect(middle.scrolledRight).toBe(sideways);
      expect(middle.apart).toBeLessThanOrEqual(0.5);
      expect(middle.top).toBe("TH");
      expect(middle.fill).toMatch(/^rgb\(/);
      expect(middle.heads).toBe(1);
    }

    // the last row takes the header along, inside the table
    const height = before.tableBottom - before.tableTop;
    const leaving = await settled(page, height - before.headHeight / 2, (r) => r.headTop < -5 && r.headTop > -before.headHeight);
    expect(leaving.headBottom).toBeLessThanOrEqual(leaving.tableBottom + 1);
    const gone = await settled(page, height + 60, (r) => r.headBottom < 0);
    // Not over with the table scrolled past, as it is when a chat opens at its end: Chromium keeps an animation that
    // starts out finished on the main thread, and the header then trails a fast scroll back up.
    expect(gone.moving).toBe("running");
  });
}

test("a table no taller than the chat scrolls away whole, as before", async ({ openApp }) => {
  const page = await openApp({ path: `/persona/${MAIN_ID}`, viewport: { width: 1280, height: 800 }, apiOverride: chat(`${filler(4)}\n\n${table(4)}\n\n${filler(20)}`) });
  await page.locator(TABLE).waitFor();
  const read = await at(page, 60);
  expect(read.marked).toBe(false);
  expect(read.headTop - read.tableTop).toBeLessThanOrEqual(1);
});

test("a table still streaming gets its header at the top once it outgrows the chat, and the chat still follows its end", async ({ openApp }) => {
  let push: ((message: Record<string, unknown>) => void) | undefined;
  const page = await openApp({
    path: `/persona/${MAIN_ID}`,
    viewport: { width: 1280, height: 800 },
    apiOverride: chat(filler(2)),
    onSocketMessage: (_message, send) => { push = send; },
  });
  await expect.poll(() => push !== undefined).toBe(true);
  const base = { machine_id: MACHINE.id, session_id: MAIN_ID };
  push!({ type: "items", ...base, from_seq: 2, to_seq: 3, items: [{ id: "u9#0", seq: 3, role: "user", kind: "text", text: "List every service", ts: AT }] });
  // the last row of an unfinished table may not be drawn yet
  const drawn = () => page.locator(`${TABLE} tbody tr`).count();
  push!({ type: "delta", ...base, text: table(3) });
  await expect.poll(drawn).toBeGreaterThanOrEqual(2);
  await expect(page.locator(".md-table[data-tall-table]")).toHaveCount(0);

  for (const rows of [30, 45]) {
    push!({ type: "delta", ...base, text: table(rows) });
    await expect.poll(drawn).toBeGreaterThanOrEqual(rows - 1);
    await expect(page.locator(".md-table[data-tall-table]")).toHaveCount(1);
    await expect.poll(() => page.evaluate((selector) => {
      const chat = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const head = document.querySelector<HTMLTableElement>(selector)!.tHead!.getBoundingClientRect();
      return {
        end: chat.scrollHeight - chat.clientHeight - chat.scrollTop <= 2,
        top: Math.abs(head.top - chat.getBoundingClientRect().top) < 2,
      };
    }, TABLE)).toEqual({ end: true, top: true });
  }
});

/** The middle of a header or body cell's first words, in the window. */
function words(page: Page, cell: string) {
  return page.locator(`${TABLE} ${cell}`).first().evaluate((el) => {
    const range = document.createRange();
    range.selectNodeContents(el);
    const r = range.getClientRects()[0]!;
    return { left: r.left + 1, right: r.right - 1, y: r.top + r.height / 2 };
  });
}

test("a selection dragged up the table goes to the rows in view, and to the header only where it is at rest", async ({ openApp }) => {
  const page = await openApp({ path: `/persona/${MAIN_ID}`, viewport: { width: 1280, height: 800 }, apiOverride: chat(`${filler(4)}\n\n${table(60)}\n\n${filler(30)}`) });
  await page.locator(TABLE).waitFor();
  const read = await settled(page, 900, (r) => r.headTop <= 0 && r.headTop > -2);
  const drag = async (from: { left: number; y: number }, to: { left: number; y: number }) => {
    await page.mouse.move(from.left, from.y);
    await page.mouse.down();
    await page.mouse.move(to.left, to.y, { steps: 8 });
    const text = await page.evaluate(() => getSelection()!.toString());
    await page.mouse.up();
    return text;
  };
  const chatTop = await page.evaluate(() => document.querySelector("[data-chat-scroll]")!.getBoundingClientRect().top);
  const x = (await words(page, "th")).left + 20;
  // up to the pinned header's middle, from a row well below it
  const text = await drag({ left: x, y: chatTop + 400 }, { left: x, y: chatTop + read.headTop + read.headHeight / 2 });
  expect(text).toContain("Service ");
  expect(text).not.toContain(HEAD[1]);
  expect(text).not.toMatch(/Service 1\b/);

  // and from the paragraph under the table, with its last rows in view
  await page.evaluate(() => getSelection()!.removeAllRanges());
  await settled(page, read.tableBottom - read.tableTop - 500, (r) => r.headTop <= 0 && r.headTop > -2);
  const below = await drag({ left: x, y: chatTop + 540 }, { left: x, y: chatTop + read.headTop + read.headHeight / 2 });
  expect(below).toMatch(/Service 60\b/);
  expect(below).not.toContain(HEAD[1]);
  expect(below).not.toMatch(/Service 1\b/);

  await page.evaluate(() => getSelection()!.removeAllRanges());
  await settled(page, -120, (r) => r.headTop > 100);
  const head = await words(page, "th");
  const row = await words(page, "tbody tr:nth-child(2) td");
  const whole = await drag({ left: row.right, y: row.y }, { left: head.left, y: head.y });
  expect(whole).toContain(HEAD[1]);
  expect(whole).toMatch(/Service 1\b/);
});

test("a comment on the header's words is marked where the header is at rest, not on the row it was over", async ({ openApp }) => {
  const page = await openApp({ path: `/persona/${MAIN_ID}`, viewport: { width: 1280, height: 800 }, apiOverride: chat(`${filler(4)}\n\n${table(60)}\n\n${filler(30)}`) });
  await page.locator(TABLE).waitFor();
  await settled(page, 900, (r) => r.headTop <= 0 && r.headTop > -2);
  const head = await words(page, "th:nth-child(2)");
  await page.mouse.move(head.left, head.y);
  await page.mouse.down();
  await page.mouse.move(head.right, head.y, { steps: 8 });
  await page.mouse.up();
  const bar = page.locator("[data-comment-bar]");
  await bar.getByRole("textbox").click();
  await page.keyboard.type("Which checks?");
  await bar.getByRole("button", { name: "Save comment", exact: true }).click();
  const pin = page.locator('[data-comment-pin="1"]');
  await expect(pin).toBeAttached();
  // from the table's top edge, in the chat's content
  const place = () => pin.evaluate((el, selector) => el.getBoundingClientRect().top - document.querySelector(selector)!.getBoundingClientRect().top, TABLE);
  await expect.poll(async () => Math.abs(await place()) < 40).toBe(true);
  // a jump to it from the composer goes to the table's top, not to where the header is now
  await at(page, 1300);
  await page.locator("[data-comment-chip-row] [data-comment-preview] button").first().click();
  await expect.poll(() => page.evaluate((selector) => {
    const chat = document.querySelector("[data-chat-scroll]")!.getBoundingClientRect();
    const top = document.querySelector(selector)!.getBoundingClientRect().top - chat.top;
    return top > 0 && top < chat.height / 2;
  }, TABLE)).toBe(true);
  // and still there when the marks are measured again, further down
  await at(page, 1300);
  await page.setViewportSize({ width: 1279, height: 790 });
  await at(page, 1300);
  expect(Math.abs(await place())).toBeLessThan(40);
});
