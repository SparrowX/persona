import { onCredentialChange } from "./api";
import { conversationDeleted, conversationDeletionScope, onConversationDeleted } from "./conversation-deleted";
import type { TaskNote } from "./types";

// One compact outcome per confirmed task for the lifetime of its conversation in this login. A list update or
// reconnect can discard a detail row while the conversation and its transcript are still available.
const outcomes = new Map<string, Map<string, TaskNote>>();
const key = (mid: string, sid: string) => JSON.stringify([mid, sid]);
let scope = conversationDeletionScope();

export function sessionTaskOutcomes(mid: string, sid: string): Map<string, TaskNote> | undefined {
  if (!mid || !sid || conversationDeleted(mid, sid)) return undefined;
  const current = conversationDeletionScope();
  if (scope !== current) {
    scope = current;
    outcomes.clear();
  }
  const id = key(mid, sid);
  let tasks = outcomes.get(id);
  if (!tasks) outcomes.set(id, tasks = new Map());
  return tasks;
}

onConversationDeleted((mid, sid) => outcomes.delete(key(mid, sid)));
onCredentialChange(() => outcomes.clear());
