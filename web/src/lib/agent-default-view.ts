// Settings › Agents › Agent preferences › "Default Agent view" (#40706): read-side helpers kept on the first screen.
// The writer lives in lib/agent-default-view-write.ts so Settings write logic stays out of the first-screen bundle.
import { useSyncExternalStore } from "react";
import type { SessionView } from "./router";

export type AgentDefaultView = SessionView;

export const AGENT_DEFAULT_VIEW_KEY = "persona.agentDefaultView";
export const DEFAULT_AGENT_VIEW: AgentDefaultView = "chat";

type ReadStore = Pick<Storage, "getItem">;

/** Which view this browser opens an Agent page in by default when no explicit URL or per-session choice exists. */
export function agentDefaultView(store?: ReadStore): AgentDefaultView {
  try {
    const s = store ?? (typeof localStorage === "undefined" ? undefined : localStorage);
    return s?.getItem(AGENT_DEFAULT_VIEW_KEY) === "term" ? "term" : DEFAULT_AGENT_VIEW;
  } catch {
    return DEFAULT_AGENT_VIEW;
  }
}

export function subscribeAgentDefaultView(listener: () => void): () => void {
  if (typeof window === "undefined") return () => {};
  const onStorage = (e: StorageEvent) => {
    if (e.key === AGENT_DEFAULT_VIEW_KEY || e.key === null) listener();
  };
  window.addEventListener("storage", onStorage);
  return () => window.removeEventListener("storage", onStorage);
}

export function useAgentDefaultView(): AgentDefaultView {
  return useSyncExternalStore(subscribeAgentDefaultView, () => agentDefaultView(), () => DEFAULT_AGENT_VIEW);
}
