import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import type { UserMessage } from "../../lib/turns";
import { Button } from "../../ui/atoms";

export default function EmptyResponse({ user, explained, onRetry }: {
  user: UserMessage;
  /** The chat already says why there is no reply (a restart notice): only Retry stays here. */
  explained?: boolean;
  onRetry?: (user: UserMessage, signal: AbortSignal) => Promise<boolean>;
}) {
  const pending = useRef<AbortController>(null);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  useEffect(() => () => pending.current?.abort(), []);

  const retry = async () => {
    if (!onRetry || pending.current) return;
    const request = new AbortController();
    pending.current = request;
    setBusy(true);
    try {
      const sent = await onRetry(user, request.signal);
      if (!request.signal.aborted) setFailed(!sent);
    } catch {
      if (!request.signal.aborted) setFailed(true);
    } finally {
      pending.current = null;
      if (!request.signal.aborted) setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-2 text-sm text-ink-2">
        <span role="status">{t(failed ? "chat-empty-response.recover_failed" : "chat-empty-response.no_response")}</span>
        {onRetry && <Button size="sm" tone="quiet" className="touch-hit" busy={busy} onClick={() => void retry()}>
          {t("chat-lines.retry")}
        </Button>}
      </div>
      {onRetry && !failed && !explained && (
        <p className="text-xs text-ink-3">{t("chat-empty-response.no_response_hint")}</p>
      )}
    </div>
  );
}
