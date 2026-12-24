// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Markdown } from "./Markdown";
import { tableHtml } from "./tableCopy";

// A tall table's header row stays at the top of the area it scrolls in (#40436, table-head.css). jsdom has no layout and
// no scroll timelines: heights are set by hand and the ResizeObserver reports when the test says so; the geometry itself
// is checked in a browser (e2e/ui/table-sticky-head.spec.ts).

class FakeResize {
  static all: FakeResize[] = [];
  targets: Element[] = [];
  constructor(readonly report: ResizeObserverCallback) {
    FakeResize.all.push(this);
  }
  observe(el: Element) {
    this.targets.push(el);
  }
  unobserve(el: Element) {
    this.targets = this.targets.filter((t) => t !== el);
  }
  disconnect() {
    this.targets = [];
  }
}

const text = ["| Service | State |", "| --- | --- |", "| api | ok |", "| web | ok |"].join("\n");

let chat: HTMLDivElement;
let root: Root;

beforeEach(() => {
  FakeResize.all = [];
  vi.stubGlobal("ResizeObserver", FakeResize);
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  chat = document.createElement("div");
  chat.setAttribute("data-chat-scroll", "");
  document.body.append(chat);
});

afterEach(() => {
  act(() => root?.unmount());
  chat.remove();
  vi.unstubAllGlobals();
});

function render(into: Element = chat) {
  const content = document.createElement("div");
  into.append(content);
  root = createRoot(content);
  act(() => root.render(createElement(Markdown, { text })));
  const table = content.querySelector("table")!;
  return { table, wrap: table.parentElement as HTMLElement };
}

const height = (el: Element, key: "clientHeight" | "offsetHeight", px: number) =>
  Object.defineProperty(el, key, { configurable: true, get: () => px });

/** Lays the table out at a height (its border and scrollbar take 13px of it) in an area of a height, and reports one of them. */
function laidOut(table: HTMLTableElement, tall: number, area: number, named: Element = table, box: Element = chat) {
  height(table, "offsetHeight", tall);
  height(table, "clientHeight", tall - 13);
  height(table.tHead!, "offsetHeight", 34);
  height(box, "clientHeight", area);
  const obs = FakeResize.all.find((o) => o.targets.includes(named))!;
  act(() => obs.report([{ target: named } as unknown as ResizeObserverEntry], obs as unknown as ResizeObserver));
}

describe("a tall table's header row", () => {
  it("may go down its table as far as the last row, once the table is taller than the chat", () => {
    const { table, wrap } = render();
    laidOut(table, 1500, 600);
    expect(wrap.hasAttribute("data-tall-table")).toBe(true);
    // to the bottom inside the table's border and its own scrollbar, less the header
    expect(wrap.style.getPropertyValue("--head-travel")).toBe("1453px");
  });

  it("leaves a table no taller than the chat as it was", () => {
    const { table, wrap } = render();
    laidOut(table, 600, 600);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
    expect(wrap.style.getPropertyValue("--head-travel")).toBe("");
  });

  it("follows a streaming table that grows, and one that gets short again", () => {
    const { table, wrap } = render();
    laidOut(table, 400, 600);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
    laidOut(table, 700, 600);
    expect(wrap.style.getPropertyValue("--head-travel")).toBe("653px");
    laidOut(table, 740, 600);
    expect(wrap.style.getPropertyValue("--head-travel")).toBe("693px");
    laidOut(table, 500, 600);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
    expect(wrap.style.getPropertyValue("--head-travel")).toBe("");
  });

  it("is told apart again when only the chat's height changes", () => {
    const { table, wrap } = render();
    laidOut(table, 700, 800);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
    laidOut(table, 700, 500, chat);
    expect(wrap.hasAttribute("data-tall-table")).toBe(true);
  });

  it("measures against the window on a page with no chat", () => {
    const page = document.createElement("div");
    document.body.append(page);
    const { table, wrap } = render(page);
    laidOut(table, 900, 800, table, document.documentElement);
    expect(wrap.hasAttribute("data-tall-table")).toBe(true);
    laidOut(table, 900, 1000, document.documentElement, document.documentElement);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
    act(() => root.unmount());
    page.remove();
    delete (document.documentElement as { clientHeight?: number }).clientHeight;
  });

  it("follows a fold that opens: the box it was in no longer scrolls, the chat around it does", () => {
    const fold = document.createElement("div");
    fold.setAttribute("data-fold-scroll", "");
    chat.append(fold);
    const { table, wrap } = render(fold);
    height(chat, "clientHeight", 600);
    laidOut(table, 1500, 120, table, fold);
    expect(wrap.hasAttribute("data-tall-table")).toBe(true);
    // Expand: the box grows to hold it all, and the table itself keeps its size
    fold.removeAttribute("data-fold-scroll");
    laidOut(table, 1500, 1560, fold, fold);
    expect(wrap.hasAttribute("data-tall-table")).toBe(true);
    // the chat is watched too: taller than the table now
    laidOut(table, 1500, 1700, chat);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
  });

  it("does not read a table again, or one not laid out yet, when only the area's height changes", () => {
    const { table, wrap } = render();
    let reads = 0;
    const watchReads = () => {
      reads = 0;
      for (const [el, key] of [[table, "offsetHeight"], [table, "clientHeight"], [table, "offsetTop"], [table, "scrollWidth"], [table.tHead!, "offsetHeight"]] as const) {
        Object.defineProperty(el, key, { configurable: true, get: () => { reads++; return 0; } });
      }
    };
    watchReads();
    height(chat, "clientHeight", 600);
    const obs = FakeResize.all.find((o) => o.targets.includes(chat))!;
    const areaReport = () => act(() => obs.report([{ target: chat } as unknown as ResizeObserverEntry], obs as unknown as ResizeObserver));
    // a document's chunk off screen has had no report of its own: reading it would lay the chunk out
    areaReport();
    expect(reads).toBe(0);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);

    // after its own report, the height it had then is the one compared
    laidOut(table, 1500, 600);
    expect(wrap.hasAttribute("data-tall-table")).toBe(true);
    watchReads();
    height(chat, "clientHeight", 1600);
    areaReport();
    expect(reads).toBe(0);
    expect(wrap.hasAttribute("data-tall-table")).toBe(false);
  });

  it("adds no second header and nothing to a copied table", () => {
    const { table, wrap } = render();
    const before = tableHtml(table);
    laidOut(table, 1500, 600);
    expect(wrap.querySelectorAll("thead")).toHaveLength(1);
    expect(tableHtml(table)).toBe(before);
  });

  it("stops watching the chat with the last table", () => {
    const { table } = render();
    laidOut(table, 1500, 600);
    const obs = FakeResize.all.find((o) => o.targets.includes(table))!;
    expect(obs.targets).toContain(chat);
    act(() => root.unmount());
    expect(obs.targets).toEqual([]);
  });
});

describe("table-head.css", () => {
  const css = readFileSync(join(__dirname, "table-head.css"), "utf8").replace(/\/\*[^]*?\*\//g, "");

  it("runs only where the scroll can drive it: an older browser would play it once and leave the header at the bottom", () => {
    const open = css.indexOf("@supports (animation-timeline:");
    expect(open).toBeGreaterThanOrEqual(0);
    expect(css.slice(0, open)).not.toContain("{");
    let depth = 0;
    let close = open;
    for (let i = css.indexOf("{", open); i < css.length; i++) {
      if (css[i] === "{") depth++;
      else if (css[i] === "}" && --depth === 0) {
        close = i;
        break;
      }
    }
    // only the keyframes are outside it
    expect(css.slice(close + 1).trim()).toMatch(/^@keyframes md-table-head[^]*\}$/);
    expect(css.slice(close + 1)).not.toMatch(/animation|\.md-table/);
  });

  it("covers the distance in the part of the range it takes, and is never over with the table just scrolled past", () => {
    const times = Number(css.match(/animation-range:[^;]*var\(--head-travel\) \* (\d+)\)/)?.[1]);
    const done = Number(css.match(/([\d.]+)%, 100% \{ transform: translateY\(var\(--head-travel\)\); \}/)?.[1]);
    expect(times).toBeGreaterThan(1);
    // pixel for pixel with the scroll
    expect((times * done) / 100).toBeCloseTo(1);
  });

  it("stops under a sticky bar already at the top, and not in an exported image", () => {
    expect(css).toMatch(/view-timeline-inset:\s*var\(--sticky-top, 0px\) 0px;/);
    for (const rule of css.match(/^.*\.md-table[^{]*>\s*table[^{]*\{/gm) ?? []) expect(rule).toContain(":not([data-export-sheet] *)");
    expect(css.match(/^.*\.md-table[^{]*>\s*table[^{]*\{/gm)).toHaveLength(3);
  });
});
