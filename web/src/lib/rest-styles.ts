// The page's whole stylesheet, in place of the first screen's part of it (src/first-screen-css.ts). It is asked for with
// the rest of the words (src/i18n/index.ts). The whole file goes right after the part it replaces: its rules keep their
// order among themselves and before the stylesheets that lazily loaded pages add.
import { restCatalogAskedByInput } from "./first-screen-gate";

/** How long a piece of a drawn page, or an overlay, waits for the whole file, its words being in, before it goes on with
 *  the part. */
const PIECE_MS = 3_000;
/** When a failed load is tried again, unless a page asks before. */
const AGAIN_MS = 30_000;

let whole: Promise<void> | undefined;
let again: ReturnType<typeof setTimeout> | undefined;

/** For a page that needs the whole file: resolves once it applies; undefined when the page has it already (the dev
 *  server, an address that links it itself). A failed load is not kept. */
export function restStyles(): Promise<void> | undefined {
  if (whole) return whole;
  const part = typeof document === "undefined" ? null : document.querySelector<HTMLLinkElement>("link[data-whole-href]");
  if (!part) return undefined;
  whole = new Promise<void>((resolve, reject) => {
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.crossOrigin = "";
    // Nothing drawn yet needs it, so what is still on its way goes first, unless a press asked for it: the page that opens
    // then waits for it.
    if (!restCatalogAskedByInput()) link.fetchPriority = "low";
    link.href = part.dataset.wholeHref!;
    link.onload = () => {
      part.remove();
      resolve();
    };
    link.onerror = () => {
      link.remove();
      whole = undefined;
      clearTimeout(again);
      again = setTimeout(restStyles, AGAIN_MS);
      // Named as a file of the build that did not load, so the page recovers from it as from a script that is gone:
      // one reload by itself, then the error with Reload (lib/chunk-recovery.ts isChunkError).
      reject(Object.assign(new Error("the page's stylesheet did not load"), { name: "ChunkLoadError" }));
    };
    part.after(link);
  });
  whole.catch(() => {}); // the drawn conversation has all its rules: only a page that needs the file fails without it
  return whole;
}

/** For what can be drawn with the part: waits for a load that is out, PIECE_MS at most, and never fails. */
export function pieceStyles(): Promise<unknown> | undefined {
  return whole && Promise.race([whole.catch(() => {}), new Promise((resolve) => { setTimeout(resolve, PIECE_MS); })]);
}
