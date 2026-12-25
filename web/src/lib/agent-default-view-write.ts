// Settings › Agents › Agent preferences › "Default Agent view" (#40706): write-side helper kept off the first screen.
import { AGENT_DEFAULT_VIEW_KEY, type AgentDefaultView } from "./agent-default-view";

type WriteStore = Pick<Storage, "getItem" | "setItem" | "removeItem">;

export function setAgentDefaultView(view: AgentDefaultView, store?: WriteStore): void {
  const custom = store !== undefined;
  try {
    const s = store ?? (typeof localStorage === "undefined" ? undefined : localStorage);
    if (!s) return;
    const oldValue = s.getItem(AGENT_DEFAULT_VIEW_KEY);
    const nextValue = view === "term" ? "term" : null;
    if (nextValue === null) s.removeItem(AGENT_DEFAULT_VIEW_KEY);
    else s.setItem(AGENT_DEFAULT_VIEW_KEY, nextValue);
    if (!custom && typeof window !== "undefined") {
      try {
        window.dispatchEvent(new StorageEvent("storage", { key: AGENT_DEFAULT_VIEW_KEY, oldValue, newValue: nextValue }));
      } catch {
        window.dispatchEvent(new Event("storage"));
      }
    }
  } catch {
    // storage unavailable: nothing is kept, the default ("chat") stays
  }
}
