import { useLayoutEffect } from "react";

/** Where a chat was scrolled to when its rows left the page, until the end of that commit. */
export interface RowSwap { top?: number }

/** Keeps the scroll while a chat's rows give way to the same rows drawn another way (whole, the fallback, a window).
 *  React takes the old ones out before the new ones go in, and Safari's engine lays the page out in between: with no
 *  rows left the scroll is cut to 0, and stays there. A layout effect's cleanup runs before its rows are taken out. */
export function useRowSwap(scroller: HTMLElement | null, swap: RowSwap | undefined): void {
  useLayoutEffect(() => {
    if (!scroller || !swap) return undefined;
    if (swap.top !== undefined && scroller.scrollTop < swap.top) scroller.scrollTop = swap.top;
    return () => {
      swap.top = scroller.scrollTop;
      queueMicrotask(() => { swap.top = undefined; });
    };
  }, [scroller, swap]);
}
