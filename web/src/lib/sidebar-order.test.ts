// @vitest-environment jsdom
// What the sidebar's Agents block draws, as Forward to reads it (#28723, lib/sidebar-order.ts): the page's order of its
// rows and its groups' marks, a folded group's Agents after its drawn rows, and the order kept once the block is gone.
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";
import { SidebarOrderMark, SidebarOrderScope } from "../views/SidebarOrderMark";
import { sessionRowKey } from "./child-sessions";
import { dropMark, noteMark, orderedReg, resetSidebarOrder, sidebarAgentsOrder } from "./sidebar-order";
import type { Session } from "./types";

afterEach(() => {
  resetSidebarOrder();
  document.body.replaceChildren();
});

const glide: string[] = [];
const reg = orderedReg((k: string) => (el: HTMLElement | null) => void (el && glide.push(k)));
/** A block as the page has it: `m:<title>:<keys>` a mark, `s:<key>` an Agent's row, anything else another row. */
function draw(items: string[]) {
  const block = document.createElement("div");
  const els = items.map((it) => {
    if (it.startsWith("m:")) {
      const [, title, keys] = it.split(":");
      const el = document.createElement("span");
      noteMark(el, title, keys ? keys.split(",") : []);
      return el;
    }
    const el = document.createElement("a");
    reg(it)(el);
    return el;
  });
  block.append(...els);
  document.body.append(block);
  return { block, els };
}

describe("the sidebar's Agents order", () => {
  it("is none until the block is drawn", () => {
    expect(sidebarAgentsOrder()).toBeNull();
  });

  it("is the rows in the page's order, each under the last mark above it, the rows above every mark under none", () => {
    const { els } = draw(["s:m/top", "m:Pinned:m/p", "s:m/p", "m:Mac:m/a,m/b", "t:tab", "s:m/b", "s:m/a"]);
    expect(sidebarAgentsOrder()).toEqual([
      { title: "", keys: ["m/top"] },
      { title: "Pinned", keys: ["m/p"] },
      { title: "Mac", keys: ["m/b", "m/a"] },
    ]);
    // a row that moves (a sort, a hover released) is read where it is now
    els[5].before(els[6]);
    expect(sidebarAgentsOrder()?.[2]).toEqual({ title: "Mac", keys: ["m/a", "m/b"] });
    // the glide still gets every row
    expect(glide).toContain("t:tab");
  });

  it("lists a folded group's Agents in its place, after its drawn rows, once each, and leaves out an empty group", () => {
    draw(["m:Mac:m/a,m/b,m/c", "s:m/c", "m:Box:b/x", "m:Empty:", "m:Again:m/a"]);
    expect(sidebarAgentsOrder()).toEqual([
      { title: "Mac", keys: ["m/c", "m/a", "m/b"] },
      { title: "Box", keys: ["b/x"] },
    ]);
  });

  it("keeps the drawn order for slash-containing ids through SidebarOrderMark and orderedReg", async () => {
    const first = { machine_id: "m/a", session_id: "s" } as Session;
    const second = { machine_id: "m", session_id: "a/s" } as Session;
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    await act(async () => {
      root.render(
        createElement(SidebarOrderScope.Provider, { value: true },
          createElement(SidebarOrderMark, { title: "Mac", sessions: [first, second] }),
          createElement("a", { ref: reg(sessionRowKey("m", "a/s")) }),
          createElement("a", { ref: reg(sessionRowKey("m/a", "s")) }),
        ),
      );
    });
    expect(sidebarAgentsOrder()).toEqual([{
      title: "Mac",
      keys: [sessionRowKey("m", "a/s", ""), sessionRowKey("m/a", "s", "")],
    }]);
    act(() => root.unmount());
    host.remove();
  });

  it("keeps the order it had when the block goes, until it is drawn again", () => {
    const { block, els } = draw(["m:Mac:m/a", "s:m/a"]);
    // the block going: its marks dropped while its elements are still in the page, then taken out
    dropMark(els[0]);
    block.remove();
    expect(sidebarAgentsOrder()).toEqual([{ title: "Mac", keys: ["m/a"] }]);
    draw(["m:Box:b/x"]);
    expect(sidebarAgentsOrder()).toEqual([{ title: "Box", keys: ["b/x"] }]);
  });
});
