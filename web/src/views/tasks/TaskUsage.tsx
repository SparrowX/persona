import { Suspense } from "react";
import { useTaskUsageDetail, useTaskUsageRow, type UsageTarget } from "../../features/tasks/usage";
import { t } from "../../i18n";
import type { TodoUsageSummary, TodoUsageTotal } from "../../lib/todo-usage-wire";
import { formatTokens } from "../../lib/tokens";
import { formatCost } from "../../lib/turn-cost";
import { lazyPage } from "../../lib/lazy-page";
import { Button, Spinner } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";

const UsageRateSettings = lazyPage(
  () => import("../settings/UsageRateSettings").then((m) => m.UsageRateSettings),
  { listed: false },
);

function amount(usage: TodoUsageTotal) {
  const usd = usage.usd;
  return usd == null ? t("task-usage.no_price") : t("task-usage.estimate", { cost: formatCost(usd) });
}

function headline(summary: TodoUsageSummary, failed = false) {
  const { usage } = summary;
  const parts = [];
  if (summary.found === 0) {
    parts.push(t("task-usage.unavailable"));
  } else {
    parts.push(t("task-usage.tokens", { count: formatTokens(usage.total) }));
    if (usage.usd != null) {
      parts.push(amount(usage), summary.custom ? t("task-usage.custom_rate") : t("task-usage.public_rate"));
    }
    if (summary.partial) parts.push(t("task-usage.partial"));
  }
  if (summary.stale || failed) parts.push(t("task-usage.stale"));
  return parts.join(" · ");
}

export function TaskUsageLine(target: UsageTarget) {
  const summary = useTaskUsageRow(target);
  if (!summary?.sessions || !summary.found) return null;
  const text = headline(summary);
  return <span className="block min-w-0 truncate text-submeta text-ink-2 tabular-nums" title={text} data-testid="task-usage-line">{text}</span>;
}

function Counts({ usage }: { usage: TodoUsageTotal }) {
  return (
    <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-submeta text-ink-2 tabular-nums">
      {([
        [t("task-usage.input"), usage.input], [t("task-usage.output"), usage.output],
        [t("task-usage.read"), usage.cache_read], [t("task-usage.write"), usage.cache_write],
      ] as const).map(([name, value]) => (
        <div key={name} className="flex flex-wrap justify-between gap-x-1">
          <dt>{name}</dt>
          <dd className="font-medium text-ink">{formatTokens(value)}</dd>
        </div>
      ))}
      {usage.cache_write_1h > 0 && (
        <div className="col-span-2 flex flex-wrap justify-between gap-x-2 text-ink-3">
          <dt>{t("task-usage.hour")}</dt>
          <dd>{formatTokens(usage.cache_write_1h)}</dd>
        </div>
      )}
    </dl>
  );
}

function Breakdown({ name, usage, note }: { name: string; usage: TodoUsageTotal; note?: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <div className="flex flex-wrap items-baseline justify-between gap-x-2">
        <span className="min-w-0 font-medium text-ink [overflow-wrap:anywhere]">{name}</span>
        <span className="text-submeta tabular-nums">
          {formatTokens(usage.total)}{usage.requests > 0 && ` · ${amount(usage)}`}
        </span>
      </div>
      {note && <span className="text-submeta text-ink-3">{note}</span>}
      <Counts usage={usage} />
    </div>
  );
}

export function TaskUsage({ canWrite, ...target }: UsageTarget & { canWrite: boolean }) {
  const result = useTaskUsageDetail(target);
  if (!result) return null;
  const { value, failed } = result;
  if (!value) {
    return failed ? (
      <div className="flex flex-wrap items-center gap-2 text-submeta text-ink-2">
        {t("task-usage.unavailable")}
        <Button size="sm" className="pointer-coarse:min-h-11" icon="retry" onClick={result.retry}>{t("tasks-core.retry")}</Button>
      </div>
    ) : null;
  }
  if (!value.summary.sessions) return null;
  return (
    <DisclosureSection
      testId="task-usage" headerTestId="task-usage-toggle" lazy
      headerClassName="flex w-full min-w-0 items-center gap-2 pointer-coarse:min-h-11"
      className="rounded-control border border-line bg-inset/70 px-3 py-2 text-label text-ink-2"
      header={<span className="font-medium text-ink tabular-nums">{headline(value.summary, failed)}</span>}
      bodyClassName="mt-3 flex min-w-0 flex-col gap-3"
    >
      {value.summary.found > 0 && <Counts usage={value.summary.usage} />}
      <p className="text-submeta text-ink-2">{t("task-usage.scope")}</p>
      {value.models.length > 0 && (
        <div className="flex flex-col gap-1">
          <h4 className="font-semibold text-ink">{t("task-usage.models")}</h4>
          {value.models.map((model) => (
            <div key={JSON.stringify([model.model, model.fast])} className="flex flex-wrap justify-between gap-x-2 text-submeta">
              <span className="min-w-0 [overflow-wrap:anywhere]">
                {model.model || t("task-usage.unknown")}{model.fast && ` · ${t("task-usage.fast")}`}
                {model.price_source === "override" && ` · ${t("task-usage.custom_rate")}`}
              </span>
              <span className="tabular-nums">{formatTokens(model.usage.total)} · {amount(model.usage)}</span>
            </div>
          ))}
        </div>
      )}
      <h4 className="font-semibold text-ink">{t("task-usage.sessions")}</h4>
      {value.sessions.map((session) => (
        <div key={JSON.stringify([session.machine_id, session.session_id])} className="flex flex-col gap-2 border-t border-line pt-2">
          {session.found ? (
            <Breakdown name={session.title || session.session_id} usage={session.usage} note={session.stale ? t("task-usage.stale") : undefined} />
          ) : (
            <span className="[overflow-wrap:anywhere]">{session.title || session.session_id} · {t("task-usage.unavailable")}</span>
          )}
          {session.subagents.map((sub) => (
            <div key={sub.id} className="border-l border-line pl-3">
              <Breakdown name={t("task-usage.subagent", { id: sub.id })} usage={sub.usage} />
            </div>
          ))}
        </div>
      ))}
      {canWrite && (
        <DisclosureSection lazy header={t("task-usage.edit")} className="border-t border-line pt-2"
          headerClassName="flex w-full min-w-0 items-center gap-2 pointer-coarse:min-h-11" bodyClassName="mt-2">
          <Suspense fallback={<Spinner />}>
            <UsageRateSettings
              owner={target.owner}
              manager={target.manager}
              models={value.models.filter((m) => !m.fast).map((m) => m.model)}
            />
          </Suspense>
        </DisclosureSection>
      )}
    </DisclosureSection>
  );
}
