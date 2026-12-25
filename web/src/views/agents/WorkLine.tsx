// A turn's steps on the way to its answer in a personal agent's conversation (views/agents/AgentsView.tsx), behind one
// line (super rule 2) that is closed until somebody opens it: thoughts, tool calls, work in the background and whatever
// else the source sends that the page has no drawing for. In words, never as a block's JSON (lib/agent-more.ts blockView).
import { useState } from "react";
import { t } from "../../i18n";
import type { TurnWork, WorkStep } from "../../lib/agent-more";
import { thinkingPlainText, tokenizeThinkingText } from "../../lib/thinking-text";
import { cx } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader, DisclosureSection } from "../../ui/DisclosureSection";
import { Icon, type IconName } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { ThinkingText } from "../chat/ThinkingText";

type Steps = TurnWork["steps"];

/** The lines somebody opened, held by the page under the keys of their steps, so a line stays open while its turn grows at
 *  either end. */
export type OpenedWork = { has: (steps: Steps) => boolean; set: (steps: Steps, open: boolean) => void };

/** `onOpen`: a line is about to open. */
export function useOpenedWork(onOpen: () => void): OpenedWork {
  const [keys, setKeys] = useState<ReadonlySet<string>>(new Set());
  return {
    has: (steps) => steps.some((s) => keys.has(s.key)),
    set: (steps, open) => {
      if (open) onOpen();
      setKeys((cur) => {
        const next = new Set(cur);
        for (const { key } of steps) if (open) next.add(key); else next.delete(key);
        return next;
      });
    },
  };
}

export function WorkLine({ steps, opened, className }: { steps: Steps; opened: OpenedWork; className?: string }) {
  const open = opened.has(steps);
  const toggleExpanded = () => opened.set(steps, !open);
  return (
    <div data-work-line className={cx("w-full min-w-0 text-label text-ink-3", className)}>
      <DisclosureHeader open={open} onToggle={toggleExpanded} chevronSize={11} className="touch-hit relative flex min-w-0 items-center gap-1.5 whitespace-nowrap rounded-chip hover:text-ink-2">
        <span className="tabular-nums">{t("lib-work-groups.work")} · {t("agents-agentsview.work_steps", { count: steps.length })}</span>
      </DisclosureHeader>
      <DisclosureBody open={open} lazy className="mt-1 ml-1.5 flex min-w-0 flex-col gap-0.5 border-l-2 border-tool-rail pl-3">
        {steps.map((s) => <Step key={s.key} step={s.step} />)}
      </DisclosureBody>
    </div>
  );
}

const ICON: Record<WorkStep["of"], IconName> = { thinking: "sparkles", tool: "tool", result: "cornerDownRight", background: "clock", subagent: "agent", other: "layers" };
const ROW = "flex w-full min-w-0 items-center gap-1.5 py-0.5";

/** One step: what it was, on one line; the whole of it opens under that. */
function Step({ step }: { step: WorkStep }) {
  const { of, text, fields } = step;
  const thought = of === "thinking" ? tokenizeThinkingText(text) : undefined;
  const ownName = of === "tool" || of === "other";
  // what it was about: its words, for a call without any the first thing it was given (the command, the file)
  const about = (thought ? thinkingPlainText(thought) : text || (of === "tool" ? fields[0]?.value : "") || "").replace(/\s+/g, " ").trim();
  const brief = [ownName ? "" : step.name, about].filter(Boolean).join(" · ");
  const head = (
    <>
      <Icon name={ICON[of]} size={11} className="shrink-0" />
      <span className="max-w-1/2 shrink-0 truncate text-ink-2">{(ownName && step.name) || t(`agents-agentsview.step_${of}`)}</span>
      {brief && <span className="min-w-0 truncate">{brief}</span>}
      {step.state === "running" && <StatusMark state="working" size="sm" />}
      {step.state === "failed" && <span className="shrink-0 font-medium text-red">{t("chat-subagentcard.status_failed")}</span>}
    </>
  );
  if (!text && !fields.length) return <div className={ROW}>{head}</div>;
  return (
    <DisclosureSection lazy header={head} chevron="end" chevronSize={11} headerClassName={cx(ROW, "touch-hit relative rounded-chip hover:text-ink-2")}
      bodyClassName="mt-0.5 mb-1.5 max-h-60 min-w-0 overflow-auto rounded-control bg-inset px-2.5 py-1.5 text-ink-2 shadow-hairline">
      {text && <p className="break-words whitespace-pre-wrap">{thought ? <ThinkingText tokens={thought} /> : text}</p>}
      {fields.length > 0 && (
        <dl>
          {fields.map((f, i) => (
            <div key={i} className="flex min-w-0 gap-2">
              {f.name && <dt className="max-w-1/2 shrink-0 truncate text-ink-3" title={f.name}>{f.name}</dt>}
              <dd className="min-w-0 break-words whitespace-pre-wrap">{f.value}</dd>
            </div>
          ))}
        </dl>
      )}
    </DisclosureSection>
  );
}
