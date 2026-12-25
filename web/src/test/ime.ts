import { act } from "react";
import { vi } from "vitest";

/** Presses `key` as an input method's own, in each way a browser may report it: flagged `isComposing`, with keyCode 229,
 *  unflagged between `compositionstart` and `compositionend`, and (Safari) unflagged just after `compositionend`. The
 *  clock is held a second back meanwhile, so the next key is past the composition's tail. Returns whether every one of
 *  them had its default prevented. */
export async function acceptCandidate(el: Element, key = "Enter"): Promise<boolean> {
  const now = vi.spyOn(performance, "now").mockReturnValue(performance.now() - 1_000);
  let prevented = true;
  const press = (init: KeyboardEventInit = {}) => act(async () => {
    if (el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }))) prevented = false;
  });
  try {
    await press({ isComposing: true });
    await press({ keyCode: 229 });
    await act(async () => { el.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })); });
    await press();
    await act(async () => { el.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })); });
    await press();
    return prevented;
  } finally {
    now.mockRestore();
  }
}
