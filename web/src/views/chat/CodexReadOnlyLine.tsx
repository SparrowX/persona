// A read-only external Codex/Claude session's footer line: replaces the disabled composer with the read-only reason
// and the lazy-loaded compact takeover / continuation control, reserving height to prevent layout shift.
// Stopped resumable Agents render the standard composer directly and keep this mounted with `visible={false}` only
// to host the single TakeoverAction controller for the Header ⋯ menu.
import { Suspense, lazy } from "react";
import { t } from "../../i18n";
import { lookupActiveDescriptor } from "../../lib/driver-store";
import { sourceSubtitle } from "../../lib/format";
import type { Session } from "../../lib/types";
import { claudeForkReason } from "./ClaudeTakeoverAction";

const TakeoverAction = lazy(() => import("./TakeoverAction"));

export function CodexReadOnlyLine({
  session,
  visible,
  takeOverRequested = false,
  onTakeOverConsumed,
  continueRequested = false,
  onContinueConsumed,
  onPendingChange,
}: {
  session: Session;
  visible: boolean;
  takeOverRequested?: boolean;
  onTakeOverConsumed?: () => void;
  continueRequested?: boolean;
  onContinueConsumed?: () => void;
  onPendingChange?: (pending: boolean) => void;
}) {
  const live = lookupActiveDescriptor(session);
  const claude = Boolean(session.capabilities?.claude_takeover)
    || (session.capabilities?.takeover_kind ? session.capabilities.takeover_kind === "claude"
      : live ? Boolean(live.takeover?.supported && live.takeover.kind === "claude") : session.agent === "claude");
  const takeover = session.capabilities?.claude_takeover;
  const reason = !visible ? "" : takeover && !takeover.can_resume ? claudeForkReason(takeover.reason)
    : sourceSubtitle(session) || t("chat-chatview.view_only");
  // Keep the same DOM wrapper and child slot when `visible` flips false so an active TakeoverAction dialog
  // (portaled to document.body) never unmounts across SSE updates that remove capabilities.takeover.
  return (
    <div
      role={visible ? "status" : undefined}
      data-codex-readonly-line={visible && !claude ? "" : undefined}
      data-claude-takeover-line={visible && claude ? "" : undefined}
      hidden={!visible}
      className={visible ? "flex flex-wrap items-center gap-x-2 gap-y-1.5 rounded-card bg-inset px-3 py-2 text-xs text-ink-2" : undefined}
    >
      {visible ? <span className="min-w-0 flex-1 basis-48 break-words">{reason}</span> : null}
      <span className="flex flex-wrap items-center justify-end gap-1.5">
        <Suspense fallback={<span aria-hidden className="inline-block h-7 shrink-0" />}>
          <TakeoverAction
            key={`${session.machine_id}:${session.session_id}`}
            session={session}
            variant="compact"
            takeOverRequested={takeOverRequested}
            onTakeOverConsumed={onTakeOverConsumed}
            continueRequested={continueRequested}
            onContinueConsumed={onContinueConsumed}
            onPendingChange={onPendingChange}
          />
        </Suspense>
      </span>
    </div>
  );
}
