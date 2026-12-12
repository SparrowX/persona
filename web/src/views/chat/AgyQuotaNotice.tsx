import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { conversationSwitchState } from "../../lib/conversation-switch";
import { requestModelPicker } from "../../lib/model-switch";
import type { Session } from "../../lib/types";
import { Button } from "../../ui/atoms";
import { ErrorNotice } from "../../ui/ErrorNotice";
import { assistantPickerKey } from "./ModelPill";

export function AgyQuotaNotice({ session, assistant, limit, canPick, onDismiss }: {
  session: Session;
  assistant: boolean;
  limit?: string;
  canPick: boolean;
  onDismiss?: () => void;
}) {
  const { machine_id: machine, session_id: id, manager } = session;
  const [pending, setPending] = useState(false);
  useEffect(() => {
    if (!assistant) return;
    const controller = new AbortController();
    const read = () => {
      void conversationSwitchState({ machine_id: machine, session_id: id }, controller.signal, manager, true)
        .then((state) => {
          if (!controller.signal.aborted) setPending(state.agy_fallback_handoff_pending === true);
        }, () => {});
    };
    read();
    const interval = setInterval(read, 5000);
    return () => {
      controller.abort();
      clearInterval(interval);
    };
  }, [assistant, machine, id, manager]);
  return (
    <ErrorNotice role="status" data-error-banner="" onDismiss={onDismiss}
      message={limit || t("chat-chatview.agy_quota_reached", { launcher: session.launcher ?? "agy" })}
      description={pending ? t("chat-chatview.agy_handoff_pending") : undefined}
      actions={canPick && !pending ? (
        <Button onClick={() => requestModelPicker(assistant ? assistantPickerKey(machine, id) : `${machine}/${id}`)}>
          {t("chat-chatview.agy_switch_account")}
        </Button>
      ) : undefined}
    />
  );
}
