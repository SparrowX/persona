// The review page draws itself again on every change and swaps the new nodes in, which removes the control the keyboard
// was on: the browser then moves focus to <body>, and the next Tab starts from the top of the page (#40642). These two
// functions note where focus is before a draw and put it back after: on the same control when the new page has it,
// otherwise on the control that stands for it (the Reply button for a closed reply, a paragraph's comment button for its
// closed panel, the name button for the closed name popover).

const FOCUSABLE = "a[href], button, input, textarea, select, [tabindex]";

export interface FocusMark {
  /** The node itself: the document's own links are moved into the new page, not rebuilt. */
  node: HTMLElement;
  /** The part of the page the control belongs to, e.g. `thread:<comment id>` or `block:<section key>`. */
  scope: string;
  /** Which of that part's controls it is. */
  role: string;
  index: number;
  /** The paragraph whose comments were open. */
  section: string | null;
  caret: [number, number, "forward" | "backward" | "none"] | null;
}

type Scope = { name: string; selector: string };

function attr(value: string): string {
  return `"${value.replace(/["\\]/g, "\\$&")}"`;
}

function scopeOf(node: Element): Scope {
  if (node.matches(".review-overview-item")) return { name: `overview:${(node as HTMLElement).dataset.commentId ?? ""}`, selector: "" };
  const thread = node.closest<HTMLElement>(".review-thread[data-comment-id]");
  if (thread) {
    const id = thread.dataset.commentId ?? "";
    return { name: `thread:${id}`, selector: `.review-thread[data-comment-id=${attr(id)}]` };
  }
  if (node.closest(".review-composer-new")) return { name: "new", selector: ".review-composer-new" };
  if (node.closest(".review-name-pop")) return { name: "pop", selector: ".review-name-pop" };
  if (node.closest(".review-who")) return { name: "who", selector: ".review-who" };
  if (node.closest(".review-panel-head")) return { name: "head", selector: ".review-panel-head" };
  if (node.closest(".review-panel")) return { name: "panel", selector: ".review-panel" };
  const block = node.closest<HTMLElement>(".review-block[data-section-key]");
  if (block) {
    const key = block.dataset.sectionKey ?? "";
    return { name: `block:${key}`, selector: `.review-block[data-section-key=${attr(key)}]` };
  }
  return { name: "page", selector: "" };
}

const roleOf = (node: Element) => `${node.tagName}.${node.getAttribute("class") ?? ""}`;

/** A scope's own controls: a thread's or a popover's, without those of a scope inside it. */
function controls(root: Element, scope: Scope): HTMLElement[] {
  const within = scope.selector ? root.querySelector(scope.selector) : root;
  if (!within) return [];
  return Array.from(within.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((n) => scopeOf(n).name === scope.name);
}

function usable(node: HTMLElement | null | undefined): node is HTMLElement {
  // a phone's closed sheet is still in the page, not displayed
  return Boolean(node) && !(node as HTMLButtonElement).disabled && !node!.hidden && !node!.closest(".review-sheet-closed");
}

const isField = (node: Element) => node.tagName === "TEXTAREA" || node.tagName === "INPUT";

// Focus moves into a text box from a button only for the keyboard: after a tap it would open the on-screen keyboard.
let keyboard = false;
if (typeof document !== "undefined") {
  document.addEventListener("keydown", () => { keyboard = true; }, true);
  document.addEventListener("pointerdown", () => { keyboard = false; }, true);
}

/** Call before the page is built again (building it already moves the document's nodes). */
export function markFocus(root: Element, active: Element | null = document.activeElement): FocusMark | null {
  if (!(active instanceof HTMLElement) || active === root || !root.contains(active)) return null;
  const scope = scopeOf(active);
  const role = roleOf(active);
  const index = controls(root, scope).filter((n) => roleOf(n) === role).indexOf(active);
  let caret: FocusMark["caret"] = null;
  if (active instanceof HTMLTextAreaElement || active instanceof HTMLInputElement) {
    try {
      if (active.selectionStart !== null && active.selectionEnd !== null) caret = [active.selectionStart, active.selectionEnd, active.selectionDirection ?? "none"];
    } catch {
      // an input type without a caret
    }
  }
  const open = root.querySelector<HTMLElement>(".review-block-active[data-section-key]");
  return { node: active, scope: scope.name, role, index, section: open?.dataset.sectionKey ?? null, caret };
}

function anchorOf(root: Element, section: string | null): HTMLElement | null {
  if (!section) return null;
  return root.querySelector<HTMLElement>(`.review-block[data-section-key=${attr(section)}] .review-anchor-btn`);
}

/** Where the comments are reached from once the panel that had focus is gone or shows something else. */
function panelDoor(root: Element, mark: FocusMark): HTMLElement | null {
  return anchorOf(root, mark.section)
    ?? root.querySelector<HTMLElement>(".review-block-active .review-anchor-btn")
    ?? root.querySelector<HTMLElement>(".review-fab");
}

function scopeFor(mark: FocusMark): Scope {
  const [kind, ...rest] = mark.scope.split(":");
  const id = rest.join(":");
  if (kind === "thread") return { name: mark.scope, selector: `.review-thread[data-comment-id=${attr(id)}]` };
  if (kind === "block") return { name: mark.scope, selector: `.review-block[data-section-key=${attr(id)}]` };
  if (kind === "new") return { name: mark.scope, selector: ".review-composer-new" };
  if (kind === "pop") return { name: mark.scope, selector: ".review-name-pop" };
  if (kind === "who") return { name: mark.scope, selector: ".review-who" };
  if (kind === "head") return { name: mark.scope, selector: ".review-panel-head" };
  if (kind === "panel") return { name: mark.scope, selector: ".review-panel" };
  return { name: mark.scope, selector: "" };
}

/** The control to focus in the new page for a mark taken in the old one; null when there is none. */
export function focusTarget(root: Element, mark: FocusMark): HTMLElement | null {
  const target = standIn(root, mark);
  return target && isField(target) && !isField(mark.node) && !keyboard ? null : target;
}

function standIn(root: Element, mark: FocusMark): HTMLElement | null {
  if (root.contains(mark.node) && usable(mark.node)) return mark.node;
  const [kind, ...rest] = mark.scope.split(":");
  const id = rest.join(":");
  const first = (selector: string) => {
    const found = root.querySelector<HTMLElement>(selector);
    return usable(found) ? found : null;
  };

  if (kind === "overview") {
    // an opened comment: its card in the paragraph's threads
    return first(`.review-overview-item[data-comment-id=${attr(id)}]`)
      ?? first(`.review-thread[data-comment-id=${attr(id)}] button`)
      ?? panelDoor(root, mark);
  }

  const scope = scopeFor(mark);
  const own = controls(root, scope);
  const same = mark.index >= 0 ? own.filter((n) => roleOf(n) === mark.role)[mark.index] : undefined;
  if (usable(same)) return same;

  if (kind === "thread") {
    // Reply opens its own text box and brings it into view
    if (mark.role.includes("review-c-reply-btn") && own.some((n) => n.tagName === "TEXTAREA")) return null;
    // a reply on its way keeps the caret in its box; a closed reply leaves its Reply button
    return own.find((n) => n.tagName === "TEXTAREA" && usable(n))
      ?? own.find((n) => n.classList.contains("review-c-reply-btn") && usable(n))
      ?? own.find(usable)
      ?? panelDoor(root, mark);
  }
  if (kind === "new") return own.find((n) => n.tagName === "TEXTAREA" && usable(n)) ?? panelDoor(root, mark);
  if (kind === "pop" || kind === "who") return first(".review-who > button");
  if (kind === "block") return anchorOf(root, id);
  if (kind === "head" || kind === "panel") return own.find(usable) ?? panelDoor(root, mark);
  // the floating comments button opens the sheet
  if (mark.role.includes("review-fab")) return first(".review-panel-head button") ?? first(".review-panel button");
  return null;
}

/** Call after the new page is in. Does nothing when the new page has already put focus somewhere. */
export function restoreFocus(root: Element, mark: FocusMark | null): void {
  if (!mark) return;
  const now = document.activeElement;
  if (now && now !== document.body && now !== mark.node && root.contains(now)) return;
  const target = focusTarget(root, mark);
  if (!target || target === document.activeElement) return;
  // no scrolling: the page is where the reader left it, and the next Tab scrolls by itself
  target.focus({ preventScroll: true });
  if (mark.caret && roleOf(target) === mark.role && (target instanceof HTMLTextAreaElement || target instanceof HTMLInputElement)) {
    try {
      const end = target.value.length;
      target.setSelectionRange(Math.min(mark.caret[0], end), Math.min(mark.caret[1], end), mark.caret[2]);
    } catch {
      // an input type without a caret
    }
  }
}
