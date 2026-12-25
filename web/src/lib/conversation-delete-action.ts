import { conversationDeletionScope } from "./conversation-deleted";
import { refreshDirectionTree } from "./direction-tree";
import { t } from "../i18n";
import { credentialOwner, api, ApiError, enc } from "./api";
import { conversationManager, stampedHeaders } from "./manager-choice";
import { getState, markConversationDeleted, patchAssistant } from "./store";
import type { Session } from "./types";

export interface DeleteConversationOptions {
  endDirection?: boolean;
}

export async function readDashboardCount(s: Pick<Session, "session_id" | "manager" | "machine_id">) {
  const preview = await api<{ dashboard_count: number }>(`/assistant/conversations/${enc(s.session_id)}/delete-preview`, {
    query: { machine_id: s.machine_id }, headers: stampedHeaders(s.manager ?? conversationManager(s.session_id)),
  });
  const count = preview.dashboard_count;
  return Number.isSafeInteger(count) && count >= 0 ? count : null;
}

export async function deleteConversation(s: Session, options?: DeleteConversationOptions) {
  const owner = credentialOwner();
  const scope = conversationDeletionScope();
  const endDirection = options?.endDirection === true;
  const body = endDirection ? { machine_id: s.machine_id, end_direction: true } : { machine_id: s.machine_id };
  let answer: { ok: boolean; deleted: boolean; direction_ended?: boolean };
  try {
    answer = await api(`/assistant/conversations/${enc(s.session_id)}`, {
      method: "DELETE", json: body, headers: stampedHeaders(s.manager ?? conversationManager(s.session_id)),
    });
  } catch (error) {
    if (!(error instanceof ApiError) || error.code !== "conversation_deleted") throw error;
    // Another device already deleted it. This is still authoritative, never inferred from a generic 404.
    answer = { ok: true, deleted: true };
  }
  if (!answer.ok || !answer.deleted) throw new Error(t("conversation-delete.delete_unconfirmed"));
  if (owner === credentialOwner() && scope === conversationDeletionScope()) {
    const cur = getState().assistant;
    const wasLeader = Boolean(cur?.leaders?.includes(s.session_id));
    markConversationDeleted(s.machine_id, s.session_id);
    if (wasLeader && cur?.leaders) {
      patchAssistant({ leaders: cur.leaders.filter((id) => id !== s.session_id) });
    }
    if (endDirection || answer.direction_ended || wasLeader) {
      void refreshDirectionTree({ force: true }).catch(() => {});
    }
  }
}
