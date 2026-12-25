// @vitest-environment jsdom
import { act, useMemo } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { botRowKey, noteSidebarRow, type SidebarLocateRequest } from "../lib/sidebar-api";
import { useSidebarGlide } from "./SidebarParts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;

let host: HTMLDivElement;
let root: Root;
let frames: FrameRequestCallback[];
const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight")!;
const reads = vi.fn();
beforeEach(() => {
  frames = [];
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => frames.push(f));
  vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  reads.mockClear();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", { configurable: true, get: () => (reads(), 32) });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(() => {
    reads();
    return { top: 0, bottom: 32, height: 32, left: 0, right: 200, width: 200, x: 0, y: 0, toJSON() {} } as DOMRect;
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function Glide({ active, tick = 0 }: { active: string; tick?: number }) {
  const { nav, reg, highlight } = useSidebarGlide(active);
  return (
    <div ref={nav} data-tick={tick}>
      {highlight}
      {["a", "b", "c"].map((k) => <a key={k} ref={reg(`s:${k}`)} href={`#${k}`}>{k}</a>)}
    </div>
  );
}
const paint = () => act(() => {
  frames.splice(0).forEach((f) => f(0));
  vi.runOnlyPendingTimers();
});

describe("useSidebarGlide (#36378)", () => {
  it("checks the open row after the next paint, not in the renders that opened it", () => {
    act(() => root.render(<Glide active="s:a" />));
    paint();
    reads.mockClear();
    act(() => root.render(<Glide active="s:b" />));
    act(() => root.render(<Glide active="s:b" tick={1} />));
    act(() => root.render(<Glide active="s:b" tick={2} />));
    expect(reads).not.toHaveBeenCalled();
    paint();
    // the open row's height, then where it sits against the list
    expect(reads).toHaveBeenCalled();
  });
});

// A bot's chat has the bot's row, near the top of the list here, and its session's own far below: the list holds 300 px, so
// where it stands says which of the two it was brought to.
describe("the row of a bot's chat that is brought into view (#41197)", () => {
  const chat = "s:studio/chat";
  const AT_BOT = 0, AT_OWN = 766; // the own row's middle in the middle of the list
  const tops: Record<string, number> = { bot: 40, own: 900, other: 80 };
  function List({ active, bots = true, locate = null }: { active: string; bots?: boolean; locate?: SidebarLocateRequest | null }) {
    const { nav, reg } = useSidebarGlide(active, { request: locate, onSettled: () => {} });
    const [bot, asChat, own, other] = useMemo(() => [reg("a:bot"), reg(botRowKey(chat)), reg(chat), reg("s:studio/other")], [reg]);
    const botRow = useMemo(() => (el: HTMLElement | null) => { bot(el); asChat(el); }, [bot, asChat]);
    return (
      <div ref={nav} data-list style={{ overflowY: "auto" }}>
        {bots && <a ref={botRow} data-row="bot" href="#bot">Bot</a>}
        <a ref={own} data-row="own" href="#own">Own</a>
        <a ref={other} data-row="other" href="#other">Other</a>
      </div>
    );
  }
  const at = () => host.querySelector("[data-list]")!.scrollTop;
  const show = (props: Parameters<typeof List>[0]) => { act(() => root.render(<List {...props} />)); paint(); };
  beforeEach(() => {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const top = this.dataset.row ? tops[this.dataset.row] - at() : 0;
      return new DOMRect(0, top, 200, this.dataset.row ? 32 : 300);
    });
  });

  it("is the bot's when a link opened it, so the list stays with the bot", () => {
    show({ active: "s:studio/other" });
    show({ active: chat });
    expect(at()).toBe(AT_BOT);
  });

  it("is the chat's own when that is the row that was pressed", () => {
    show({ active: "s:studio/other" });
    noteSidebarRow(host.querySelector("[data-row=own]")!);
    show({ active: chat });
    expect(at()).toBe(AT_OWN);
    // a press says nothing of the next time it opens
    show({ active: "s:studio/other" });
    noteSidebarRow(host.querySelector("[data-row=own]")!, Date.now() - 60_000);
    show({ active: chat });
    expect(at()).toBeLessThan(AT_OWN);
  });

  it("is the bot's as soon as it is there, when the bot's address has just become its chat", () => {
    show({ active: "a:bot", bots: false });
    show({ active: chat, bots: false });
    expect(at()).toBe(AT_OWN);
    show({ active: chat });
    expect(at()).toBeLessThan(AT_OWN);
  });

  it("is the chat's own on a page that started with it: the bots, listed later, do not move the list again", () => {
    show({ active: chat, bots: false });
    expect(at()).toBe(AT_OWN);
    show({ active: chat });
    expect(at()).toBe(AT_OWN);
  });

  it("is the chat's own once it is located, also when that is done", () => {
    show({ active: "s:studio/other" });
    show({ active: chat });
    show({ active: chat, locate: { id: 1, key: chat } as SidebarLocateRequest });
    expect(at()).toBe(AT_OWN);
    show({ active: chat });
    expect(at()).toBe(AT_OWN);
  });

  it("falls back to the bot's row when Locate switches the same request id to its bot key (#41581)", () => {
    show({ active: "s:studio/other" });
    show({ active: chat });
    // Scroll away first so the bot row (at 40) is above the viewport.
    host.querySelector("[data-list]")!.scrollTop = 600;
    // Locate starts on the chat's own key, then switches to botRowKey(chat) with the same request id.
    show({ active: chat, locate: { id: 7, key: chat } as SidebarLocateRequest });
    show({ active: chat, locate: { id: 7, key: botRowKey(chat) } as SidebarLocateRequest });
    expect(at()).toBeLessThan(AT_OWN);
    expect(tops.bot - at()).toBeGreaterThanOrEqual(0);
    expect(tops.bot - at() + 32).toBeLessThanOrEqual(300);
    show({ active: chat });
    expect(at()).toBeLessThan(AT_OWN);
  });
});
