// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { relayout } from "./relayout";

describe("relayout", () => {
  const originalStartViewTransition = Object.getOwnPropertyDescriptor(document, "startViewTransition");

  afterEach(() => {
    if (originalStartViewTransition) {
      Object.defineProperty(document, "startViewTransition", originalStartViewTransition);
    } else {
      Reflect.deleteProperty(document, "startViewTransition");
    }
    vi.restoreAllMocks();
  });

  it("swallows rejected ViewTransition ready and updateCallbackDone promises while cleaning up on finished", async () => {
    const unhandled: unknown[] = [];
    const onUnhandled = (reason: unknown) => { unhandled.push(reason); };
    process.on("unhandledRejection", onUnhandled);
    try {
      const page = document.createElement("div");
      const over = document.createElement("aside");
      let resolveFinished!: () => void;
      const finished = new Promise<void>((r) => { resolveFinished = r; });
      const abortedErr = new DOMException("Transition was aborted because of invalid state. ViewTransition opt-in disabled", "InvalidStateError");
      const ready = Promise.reject(abortedErr);
      const updateCallbackDone = Promise.reject(abortedErr);
      let changed = false;

      Object.defineProperty(document, "startViewTransition", {
        configurable: true,
        writable: true,
        value: (update: () => void) => {
          update();
          return { finished, ready, updateCallbackDone };
        },
      });

      relayout(page, [over], () => { changed = true; });
      expect(changed).toBe(true);
      expect(page.style.getPropertyValue("view-transition-name")).toBe("persona-relayout-page");
      expect(over.style.getPropertyValue("view-transition-class")).toBe("persona-relayout-over");

      await new Promise((r) => setTimeout(r, 10));
      expect(unhandled).toEqual([]);

      resolveFinished();
      await finished;
      await Promise.resolve();
      expect(page.style.getPropertyValue("view-transition-name")).toBe("");
      expect(over.style.getPropertyValue("view-transition-class")).toBe("");
    } finally {
      process.off("unhandledRejection", onUnhandled);
    }
  });
});
