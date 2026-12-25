// @vitest-environment jsdom
// The outline pinned to the top of a direction's or the main conversation (#38708), drawn with the Labs switch on.
// Until the owner chooses, it opens only when the outline has items; an empty one leaves only the slim bar.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { parseOutlineAnswer, type OutlineClient, type OutlineQuery } from "../../lib/overview-outline";

const navigateMock = vi.hoisted(() => vi.fn());
const storeState = vi.hoisted(() => ({ current: { assistant: { main: "main-1", leaders: ["dir-1"] } } as Record<string, unknown> }));
vi.mock("../../lib/router", async (original) => ({ ...await original<typeof import("../../lib/router")>(), navigate: navigateMock }));
vi.mock("../../lib/store", () => ({ useStore: (pick: (s: unknown) => unknown) => pick(storeState.current) }));

import { MessageOutlineAction, resetOutlineAnchorsForTest } from "./AddToOutline";
import { PinnedOutline } from "./PinnedOutline";
import { isOutlinePinned, markOutlinePinned, openMessageOutline, outlinePin, resetOutlinePinForTest, setOutlineOpen } from "./outline-pin";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeAll(async () => {
  await initI18n("en");
});
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  localStorage.clear();
  resetOutlinePinForTest();
  resetOutlineAnchorsForTest();
  navigateMock.mockReset();
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const render = async (node: React.ReactNode) => act(async () => { root.render(node); });
const press = async (el: Element | null | undefined) => act(async () => { (el as HTMLElement).click(); });
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(text));
const bar = () => host.querySelector('[data-pinned-outline="closed"]');
const panel = () => host.querySelector('[data-pinned-outline="open"]');

function leaf(id: string) {
  return { id, direction_id: "dir-1", kind: "question", source_kind: "chat", title: `Item ${id}`, status: "concluded", revision: 1,
    read: false, source_conversation_id: "dir-1", source_message_anchor: `segment:${id}` };
}

/** An outline client whose every read answers `items` leaves (0: an empty outline). */
function client(items: number, fail = false) {
  const queries: OutlineQuery[] = [];
  const nodes = Array.from({ length: items }, (_, i) => leaf(`n${i}`));
  const c = {
    list: vi.fn(async (q: OutlineQuery) => {
      queries.push(q);
      if (fail) throw new Error("offline");
      return parseOutlineAnswer({ group_by: "day", view: "all", today: "2026-12-25",
        sections: items ? [{ key: "today", nodes: [{ id: "g", kind: "group", title: "Group", children: nodes }] }] : [],
        counts: { all: items, unread: items, read: 0, active_blocked: 0, cleared: 0 } });
    }),
    prompt: vi.fn(),
  } as unknown as OutlineClient;
  return { client: c, queries };
}

describe("PinnedOutline", () => {
  it("stays a slim bar over an empty outline, and opens on demand, remembering the choice", async () => {
    const f = client(0);
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={f.client} />);
    expect(f.queries).toEqual([{ direction: "dir-1", groupBy: "day", view: "all" }]);
    expect(bar()).not.toBeNull();
    expect(panel()).toBeNull();
    // The outline read for the decision stays hidden, so no blank panel covers the messages.
    expect(host.querySelector<HTMLElement>("[data-direction-outline]")?.closest("[hidden]")).not.toBeNull();
    await press(host.querySelector("[data-open-outline]"));
    expect(panel()).not.toBeNull();
    expect(bar()).toBeNull();
    // Opening reads again, so a panel kept hidden since the first read never shows stale rows.
    expect(f.queries).toHaveLength(2);
    expect(localStorage.getItem("persona.outline.pin.dir-1")).toBe("open");
  });

  it("opens by itself when the outline has items, closes with ×, and stays closed without reading", async () => {
    const f = client(2);
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={f.client} />);
    expect(panel()).not.toBeNull();
    expect(host.querySelector("[data-direction-outline]")?.getAttribute("data-direction-outline")).toBe("direction-chat");
    expect(host.textContent).toContain("Item n0");
    await press(host.querySelector('[aria-label="Close outline"]'));
    expect(panel()).toBeNull();
    expect(bar()).not.toBeNull();
    expect(host.querySelector("[data-direction-outline]")).toBeNull();
    expect(localStorage.getItem("persona.outline.pin.dir-1")).toBe("closed");

    // Drawn again (another visit), a closed pin reads nothing until it is opened.
    await render(null);
    const again = client(2);
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={again.client} />);
    expect(bar()).not.toBeNull();
    expect(again.queries).toHaveLength(0);
    await press(host.querySelector("[data-open-outline]"));
    expect(panel()).not.toBeNull();
    expect(again.queries).toHaveLength(1);
  });

  it("keeps the slim bar when the outline cannot be read", async () => {
    const f = client(0, true);
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={f.client} />);
    expect(bar()).not.toBeNull();
    expect(panel()).toBeNull();
  });

  it("does not snap shut when the last item goes, once it opened by itself", async () => {
    let items = 1;
    const c = { list: vi.fn(async () => client(items).client.list({})), prompt: vi.fn() } as unknown as OutlineClient;
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={c} />);
    expect(panel()).not.toBeNull();
    items = 0;
    await press(button("Unread"));
    expect(panel()).not.toBeNull();
  });

  it("draws the main conversation's own outline with Show all, and nothing for other chats", async () => {
    const f = client(1);
    await render(<PinnedOutline conversation="main-1" main onOpen={() => {}} client={f.client} />);
    expect(host.querySelector("[data-direction-outline]")?.getAttribute("data-direction-outline")).toBe("main-chat");
    expect(f.queries[0]).toEqual({ direction: "", groupBy: "day", view: "all" });
    await press(button("Show all"));
    expect(f.queries.at(-1)).toEqual({ direction: undefined, groupBy: "direction", view: "all" });
    await press(button("This conversation only"));
    expect(f.queries.at(-1)?.direction).toBe("");
    await render(<PinnedOutline main={false} onOpen={() => {}} client={f.client} />);
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
  });

  it("keeps a close made before the pin had an automatic state", async () => {
    localStorage.setItem("persona.outline.closed.dir-1", "1");
    expect(outlinePin("dir-1")).toBe("closed");
    expect(outlinePin("dir-2")).toBe("auto");
    setOutlineOpen("dir-1", true);
    expect(outlinePin("dir-1")).toBe("open");
  });

  it("marks its conversation as pinned while it is on screen", async () => {
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={client(0).client} />);
    expect(isOutlinePinned("dir-1")).toBe(true);
    expect(isOutlinePinned("dir-2")).toBe(false);
    await render(null);
    expect(isOutlinePinned("dir-1")).toBe(false);
  });
});

describe("PinnedOutline after an add from a message", () => {
  it("opens on the row just added after an empty first read, through In outline", async () => {
    // Review fix: the hidden outline read empty first; adding a message and pressing In outline must show the new row.
    const nodes: ReturnType<typeof leaf>[] = [];
    const reads: OutlineQuery[] = [];
    const c = {
      list: vi.fn(async (q: OutlineQuery) => {
        reads.push(q);
        return parseOutlineAnswer({ group_by: "day", view: "all", today: "2026-12-25",
          sections: nodes.length ? [{ key: "dir-1", nodes: [{ id: "g", kind: "group", title: "Group", children: [...nodes] }] }] : [],
          counts: { all: nodes.length, unread: nodes.length, read: 0, active_blocked: 0, cleared: 0 } });
      }),
      add: vi.fn(async () => { nodes.push({ ...leaf("new"), title: "Which hotel near the station?", source_message_anchor: "item-9" }); return {}; }),
      prompt: vi.fn(),
    } as unknown as OutlineClient;
    await render(<>
      <PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={c} />
      <MessageOutlineAction conversation="dir-1" anchor="item-9" text="Which hotel near the station?" client={c} />
    </>);
    expect(bar()).not.toBeNull();
    expect(panel()).toBeNull();
    const before = reads.length;
    await press(button("Add to outline"));
    await act(async () => { host.querySelector<HTMLFormElement>("[data-outline-add]")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
    expect(c.add).toHaveBeenCalledTimes(1);
    // The hidden outline read again after the add, and an empty first read does not pop it open by itself.
    expect(reads.length).toBeGreaterThan(before);
    expect(panel()).toBeNull();
    await press(button("In outline"));
    expect(panel()).not.toBeNull();
    expect(panel()?.textContent).toContain("Which hotel near the station?");
  });

  it("reads again when the slim bar opens a panel kept hidden since an earlier read", async () => {
    let items = 0;
    const c = { list: vi.fn(async () => client(items).client.list({})), prompt: vi.fn() } as unknown as OutlineClient;
    await render(<PinnedOutline conversation="dir-1" main={false} onOpen={() => {}} client={c} />);
    expect(bar()).not.toBeNull();
    items = 1;
    const before = (c.list as ReturnType<typeof vi.fn>).mock.calls.length;
    await press(host.querySelector("[data-open-outline]"));
    expect((c.list as ReturnType<typeof vi.fn>).mock.calls.length).toBe(before + 1);
    expect(panel()?.textContent).toContain("Item n0");
  });
});

describe("In outline", () => {
  it("opens the conversation's pinned outline in place when it is on screen", async () => {
    setOutlineOpen("dir-1", false);
    const unmark = markOutlinePinned("dir-1");
    openMessageOutline("dir-1", "dir-1");
    expect(outlinePin("dir-1")).toBe("open");
    expect(navigateMock).not.toHaveBeenCalled();
    unmark();
  });

  it("leads to the direction's page, or the Overview, when no pinned outline is on screen", () => {
    openMessageOutline("dir-1", "dir-1");
    expect(navigateMock).toHaveBeenLastCalledWith({ name: "tasks", direction: "dir-1" });
    openMessageOutline("main-1", "");
    expect(navigateMock).toHaveBeenLastCalledWith({ name: "home" });
  });

  it("from a message footer, opens the pinned outline above that conversation", async () => {
    const c = { list: vi.fn(async () => parseOutlineAnswer({ sections: [{ key: "dir-1", nodes: [{ id: "n", kind: "question", source_message_anchor: "item-1" }] }] })) } as unknown as OutlineClient;
    setOutlineOpen("dir-1", false);
    const unmark = markOutlinePinned("dir-1");
    await render(<MessageOutlineAction conversation="dir-1" anchor="item-1" text="hello" client={c} />);
    await press(button("In outline"));
    expect(outlinePin("dir-1")).toBe("open");
    expect(navigateMock).not.toHaveBeenCalled();
    unmark();
  });
});
