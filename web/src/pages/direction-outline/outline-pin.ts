// Whether a conversation's pinned outline is open (#38708; drawn only with the Labs switch on). Until the owner
// chooses, it is "auto": it opens only when the conversation's outline has items, so an empty outline never pushes a
// large blank panel over the messages. The owner's open or close is kept per conversation in this browser, and the
// slim bar's reopen button, the panel's close and a message's "In outline" read and write the same value.
import { useSyncExternalStore } from "react";
import { navigate } from "../../lib/router";
import { openOutlineDirection } from "./outline-routes";

/** "auto" until the owner opens or closes it in this conversation. */
export type OutlinePin = "auto" | "open" | "closed";

const PREFIX = "persona.outline.pin.";
// The close kept before the pin had an "auto" state: a conversation the owner closed then stays closed.
const CLOSED_PREFIX = "persona.outline.closed.";
const listeners = new Set<() => void>();
const memory = new Map<string, OutlinePin>();
// The conversations whose pinned outline is on screen now: "In outline" opens it there instead of leaving the page.
const pinned = new Map<string, number>();
// Each conversation's refresh count: bumped when its pinned outline is opened and when one of its messages is added,
// so an outline drawn (or kept hidden) since an earlier read is read again rather than opened on stale rows.
const versions = new Map<string, number>();

function storage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

function stored(key: string): OutlinePin {
  try {
    const s = storage();
    const v = s?.getItem(PREFIX + key);
    if (v === "open" || v === "closed") return v;
    return s?.getItem(CLOSED_PREFIX + key) === "1" ? "closed" : "auto";
  } catch {
    return "auto";
  }
}

export function outlinePin(key: string): OutlinePin {
  return memory.get(key) ?? stored(key);
}

export function setOutlineOpen(key: string, open: boolean): void {
  const pin: OutlinePin = open ? "open" : "closed";
  memory.set(key, pin);
  if (open) versions.set(key, (versions.get(key) ?? 0) + 1);
  try {
    storage()?.setItem(PREFIX + key, pin);
  } catch {
    // A full or blocked storage keeps the choice for this page only.
  }
  for (const l of listeners) l();
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

/** A message of this conversation went into its outline: its pinned outline, hidden or open, reads it again. */
export function outlineChanged(key: string): void {
  versions.set(key, (versions.get(key) ?? 0) + 1);
  for (const l of listeners) l();
}

/** How often this conversation's pinned outline was asked to read again (see `versions`). */
export function useOutlineRefresh(key: string): number {
  return useSyncExternalStore(subscribe, () => versions.get(key) ?? 0, () => 0);
}

/** One conversation's pin, and the owner's open/close. */
export function useOutlinePin(key: string): [OutlinePin, (open: boolean) => void] {
  const pin = useSyncExternalStore(subscribe, () => outlinePin(key), () => "auto" as const);
  return [pin, (v: boolean) => setOutlineOpen(key, v)];
}

/** Marks a conversation's pinned outline as on screen until the returned function runs. */
export function markOutlinePinned(conversation: string): () => void {
  pinned.set(conversation, (pinned.get(conversation) ?? 0) + 1);
  return () => {
    const n = (pinned.get(conversation) ?? 1) - 1;
    if (n > 0) pinned.set(conversation, n);
    else pinned.delete(conversation);
  };
}

export function isOutlinePinned(conversation: string): boolean {
  return pinned.has(conversation);
}

/** "✓ In outline": opens the conversation's pinned outline when it is on screen; otherwise the direction's page, or
 *  the Overview for the main conversation (direction ""). */
export function openMessageOutline(conversation: string | undefined, direction: string, manager?: string): void {
  if (conversation && isOutlinePinned(conversation)) {
    setOutlineOpen(conversation, true);
    return;
  }
  if (direction) openOutlineDirection(direction, undefined, manager);
  else navigate({ name: "home" });
}

/** Tests only. */
export function resetOutlinePinForTest(): void {
  memory.clear();
  listeners.clear();
  pinned.clear();
  versions.clear();
}
