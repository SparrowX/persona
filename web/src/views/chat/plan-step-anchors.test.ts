// @vitest-environment jsdom
// Focus restoration retries while the landed row is still mounting (collapsed group expansion or the virtual list's
// delayed line). The retry deadline must use one clock source so Vitest fake timers and real browsers measure the same
// elapsed time (ma-review follow-up on #41181).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { restorePlanFocus } from "./plan-step-anchors";

describe("restorePlanFocus", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    vi.useFakeTimers();
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    vi.useRealTimers();
    host.remove();
  });

  function mountScroller(): { scroller: HTMLDivElement; origin: HTMLButtonElement } {
    const scroller = document.createElement("div");
    scroller.setAttribute("data-chat-scroll", "");
    const origin = document.createElement("button");
    origin.type = "button";
    origin.textContent = "jump";
    scroller.appendChild(origin);
    host.appendChild(scroller);
    return { scroller, origin };
  }

  it("keeps retrying across several ticks until a late-mounted target appears", async () => {
    const { scroller, origin } = mountScroller();
    origin.focus();

    restorePlanFocus({ call: "c-late" }, origin);

    // The first ticks find nothing: the group is still opening / the virtualized row is not mounted yet.
    await vi.advanceTimersByTimeAsync(0);
    expect(scroller.querySelector('[data-tool-use="c-late"]')).toBeNull();
    await vi.advanceTimersByTimeAsync(100);
    expect(scroller.querySelector('[data-tool-use="c-late"]')).toBeNull();

    const target = document.createElement("button");
    target.type = "button";
    target.dataset.toolUse = "c-late";
    scroller.appendChild(target);

    await vi.advanceTimersByTimeAsync(100);
    expect(document.activeElement).toBe(target);
  });

  it("measures the 4000ms deadline with the same fake clock and returns focus to the trigger", async () => {
    const { origin } = mountScroller();

    restorePlanFocus({ call: "c-missing" }, origin);

    // Still inside the deadline: the retry chain stays alive and focus stays on body.
    await vi.advanceTimersByTimeAsync(3999);
    expect(document.activeElement).toBe(document.body);

    // At the deadline the chain stops and the trigger receives focus.
    await vi.advanceTimersByTimeAsync(2);
    expect(document.activeElement).toBe(origin);

    // No further timer is scheduled after the deadline.
    const pendingBefore = vi.getTimerCount();
    await vi.advanceTimersByTimeAsync(500);
    expect(vi.getTimerCount()).toBe(pendingBefore);
  });
});
