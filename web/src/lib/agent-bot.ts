// A bot among the personal Agents (a row with `bot`, lib/agents.ts): the page its row opens, and the line that says what
// matters now. Both are the hub's own answer put into words; nothing here works out a state or a count.
import { t } from "../i18n";
import { personalAgentDraftKey, type AgentSession } from "./agents";
import { sessionRowKey } from "./child-sessions";
import { conversationKeyDeleted } from "./conversation-deleted";
import { sendLinkText, storedPageDraft, storePageDraft } from "./drafts";
import type { Route } from "./router";
import { phaseName, stateName } from "./state-labels";

/** Where a personal Agent's row leads. A bot whose chat the hub names: that chat on its computer, the ordinary Agent chat
 *  with its questions, approvals, Stop and pictures. Everything else, a bot whose chat no list has included: its own
 *  conversation page. */
export function agentRoute({ id, bot }: Pick<AgentSession, "id" | "bot">): Route {
  return bot?.machineId && bot.sessionId ? { name: "session", mid: bot.machineId, sid: bot.sessionId } : { name: "agents", id };
}

/** Whether the open page is this row's (`activeKey`, lib/persona-nav.ts sidebarActiveKey): its conversation page, or the
 *  chat its row opens. */
export function agentRowOpen(s: Pick<AgentSession, "id" | "bot">, activeKey: string): boolean {
  const to = agentRoute(s);
  return activeKey === `a:${s.id}` || (to.name === "session" && activeKey === sessionRowKey(to.mid, to.sid));
}

/** Words typed and left on a bot's conversation page go along to the chat that opens in its place, under what waits in
 *  that chat's own box; that page is not coming back to show them. A chat deleted here keeps no words: they wait for the
 *  bot's next one. */
export function takeDraftAlong(id: string, to: Route) {
  if (to.name !== "session") return;
  const chat = `${to.mid}/${to.sid}`;
  const words = storedPageDraft(personalAgentDraftKey(id));
  if (!words.trim() || conversationKeyDeleted(chat)) return;
  sendLinkText(chat, words);
  storePageDraft(personalAgentDraftKey(id), "");
}

export type BotState = "needs_you" | "working" | "paused" | "unavailable" | "idle";

/** A bot's state in the words of the agents' states; one whose computer is out of reach is offline like it. */
export function botStateName(state: BotState): string {
  return state === "unavailable" ? t("sidebar.offline") : state === "idle" ? phaseName(state) : stateName(state);
}

/** The line under a bot's name: the question it asks, else that it needs you, works, is paused or cannot be reached; at
 *  rest its newest words, and before it has said anything what it is for. A state this page does not know reads as at
 *  rest. */
export function botLine(s: Pick<AgentSession, "bot" | "previewText">): { state: BotState; text: string } {
  const bot = s.bot;
  switch (bot?.status) {
    case "needs_you":
      return { state: bot.status, text: bot.ask?.trim() || botStateName(bot.status) };
    case "working":
    case "paused":
    case "unavailable":
      return { state: bot.status, text: botStateName(bot.status) };
    default:
      return { state: "idle", text: s.previewText?.trim() || bot?.purpose?.trim() || "" };
  }
}
