// An agent's page switches its middle in place between its conversation and its terminal (docs/web/web.md "Terminal ⇄ chat"),
// as Moshi's session page does: a "Terminal | Chat" switch in the header and ⌘J. Which one shows is the address's
// `?view=chat|term`, else what the user explicitly switched that agent to (kept per browser), else the browser's
// Default Agent view setting (lib/agent-default-view.ts, default "chat"). Passive `?view=term` arrivals never pollute
// per-agent memory. Pure helpers here, so they are tested without a DOM; the hook is the page's side of it.
import { useCallback, useEffect, useRef, useState } from "react";
import { useAgentDefaultView, type AgentDefaultView } from "./agent-default-view";
import { browserStorage } from "./compatibility";
import { isStoppedAgent, sessionCan, activityOf } from "./format";
import { paneRoute } from "./herdr-tree";
import { navigate, useRoute, type Route, type SessionView } from "./router";
import { isPaneAddress } from "./terminals";
import type { OutboxEntry } from "./outbox";
import type { Interaction, Session } from "./types";
export { canResumeOnSend, resumeMessageBody, terminalResume, type TerminalResume } from "./stopped-resume";

const KEY = "persona.sessionView";
/** How many agents' last view are kept; the oldest go first. */
const KEEP = 300;

type Store = Pick<Storage, "getItem" | "setItem">;

export const otherView = (v: SessionView): SessionView => (v === "term" ? "chat" : "term");

/** The agent has a terminal to show in place: its source lets a terminal open, and its pane is live or it is a stopped
 *  Agent (#4754), whose terminal is the shell it left, or Resume when that is gone. */
export function canShowTerminal(s: Session | undefined): boolean {
  return Boolean(s && sessionCan(s, "terminal") && (activityOf(s) !== "offline" || isStoppedAgent(s)));
}

/** The agent's terminal waits on a dialog (#7343): herdr calls the agent blocked, a screen card stands for what its
 *  terminal shows, or the newest message sent here was refused because a dialog had the terminal (dialog_open). What
 *  lights the terminal button while the conversation is shown. */
export function terminalWaits(
  s: Session | undefined,
  interactions: readonly Pick<Interaction, "kind">[],
  outbox: readonly Pick<OutboxEntry, "state" | "code" | "at">[] = [],
): boolean {
  if (!s || !canShowTerminal(s)) return false;
  const newest = outbox.reduce<Pick<OutboxEntry, "state" | "code" | "at"> | undefined>((a, e) => (!a || e.at >= a.at ? e : a), undefined);
  return s.status === "blocked" || interactions.some((ix) => ix.kind === "screen") || (newest?.state === "failed" && newest.code === "dialog_open");
}

/** The composer says "view-only": a row whose source or capabilities refuse sending. A native row from an older node
 *  (no capabilities) is not one: a message still resumes it there. */
export function viewOnlyRow(s: Session | undefined): boolean {
  return Boolean(s && !sessionCan(s, "send") && (s.source_kind || s.capabilities));
}

/** The view to draw: the address's, else the one explicitly remembered, else the browser's default view (default "chat");
 *  an explicit terminal address stays on its unavailable surface when there is no terminal. */
export function resolveView(
  url: SessionView | undefined,
  remembered: SessionView | undefined,
  canTerminal: boolean,
  defaultView: AgentDefaultView = "chat",
): SessionView {
  return url === "term" ? "term" : canTerminal ? (url ?? remembered ?? defaultView) : "chat";
}

const keyOf = (mid: string, sid: string) => `${mid}/${sid}`;

function readAll(store?: Store): Record<string, SessionView> {
  const s = store ?? browserStorage();
  if (!s) return {};
  try {
    const v: unknown = JSON.parse(s.getItem(KEY) ?? "null");
    if (!v || typeof v !== "object" || Array.isArray(v)) return {};
    return Object.fromEntries(Object.entries(v).filter(([, x]) => x === "chat" || x === "term")) as Record<string, SessionView>;
  } catch {
    return {};
  }
}

/** What an agent's page showed last in this browser. */
export function readView(mid: string, sid: string, store?: Store): SessionView | undefined {
  return readAll(store)[keyOf(mid, sid)];
}

export function rememberView(mid: string, sid: string, view: SessionView, store?: Store) {
  const s = store ?? browserStorage();
  if (!s) return;
  const all = readAll(s);
  if (all[keyOf(mid, sid)] === view) return;
  delete all[keyOf(mid, sid)]; // set again below, so the newest sits last
  all[keyOf(mid, sid)] = view;
  const keys = Object.keys(all);
  for (const k of keys.slice(0, Math.max(0, keys.length - KEEP))) delete all[k];
  try {
    s.setItem(KEY, JSON.stringify(all));
  } catch {
    // a full or blocked store: the view is just not remembered
  }
}

/**
 * Where a terminal opened from a list of panes (the "Terminal" page's tree, the sidebar's, ⌘K) goes: an agent's pane to its
 * page in the terminal view, a plain shell (it has no conversation) to the "Terminal" page.
 */
export function terminalTarget(mid: string, id: string, sessions: readonly Session[]): Route {
  if (!isPaneAddress(id)) {
    const s = sessions.find((x) => x.session_id === id);
    if (s && canShowTerminal(s)) return { ...paneRoute(s), view: "term" } as Route;
  }
  return { name: "terminal", mid, id };
}

/** The agent page's own view: what shows, how to switch it explicitly (`setView`, remembered per agent), and how to
 *  open a view without writing memory (`openView`, e.g. `⋯ › Resume in terminal`). */
export function useSessionView(mid: string, sid: string, canTerminal: boolean): [SessionView, (v: SessionView) => void, (v: SessionView) => void] {
  const route = useRoute();
  const defaultView = useAgentDefaultView();
  const [remembered, setRemembered] = useState(() => readView(mid, sid));
  useEffect(() => { setRemembered(readView(mid, sid)); }, [mid, sid]);
  const onPage = route.name === "session" || route.name === "tab";
  const view = resolveView(onPage ? route.view : undefined, remembered, canTerminal, defaultView);
  const at = useRef(route);
  at.current = route;
  const openView = useCallback((v: SessionView) => {
    const now = at.current;
    if (now.name === "session" || now.name === "tab") navigate({ ...now, view: v }, true);
    else navigate({ name: "session", mid, sid, view: v });
  }, [mid, sid]);
  const setView = useCallback((v: SessionView) => {
    const now = at.current;
    if (now.name !== "session" && now.name !== "tab") return;
    rememberView(mid, sid, v);
    setRemembered(v);
    navigate({ ...now, view: v }, true);
  }, [mid, sid]);
  return [view, setView, openView];
}
