import { useEffect, useId, useState } from "react";
import { readUsagePrices, saveUsagePrices, type UsageTarget } from "../../features/tasks/usage";
import { t } from "../../i18n";
import { credentialOwner } from "../../lib/api";
import type { TodoUsageModel, TodoUsagePrices, TodoUsagePriceTable, TodoUsageRate } from "../../lib/todo-usage-wire";
import { Button, Spinner } from "../../ui/atoms";
import { SearchableSelect } from "../../ui/SearchableSelect";
import { settingsFieldClass } from "../settings/SettingsParts";

export function TaskUsagePrices({ target, models }: { target: UsageTarget; models: TodoUsageModel[] }) {
  const { manager, owner, id } = target;
  const field = useId();
  const [table, setTable] = useState<TodoUsagePriceTable>();
  const [model, choose] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [undo, setUndo] = useState<{ model?: string; previous?: TodoUsageRate }>();
  const [failed, setFailed] = useState(false);
  const [attempt, reload] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    void readUsagePrices({ manager, owner, id }, ac.signal).then(
      (value) => {
        if (!ac.signal.aborted && credentialOwner() === owner) setTable(value);
      },
      () => { if (!ac.signal.aborted) setFailed(true); },
    );
    return () => ac.abort();
  }, [manager, owner, id, attempt]);

  if (!table) {
    if (!failed) return <Spinner />;
    return (
      // ui-placement-ok: retries the price table read after an error
      <Button icon="retry" className="pointer-coarse:min-h-11" size="sm" onClick={() => { setFailed(false); reload(attempt + 1); }}>{t("tasks-core.retry")}</Button>
    );
  }

  const { prices } = table;
  const overrides = prices.models ?? {};
  const configured = model ? (Object.hasOwn(overrides, model) ? overrides[model] : undefined) : prices.default;
  const shown = configured ?? prices.default ?? table.builtin_default;
  const choices = new Set([...models.filter((m) => !m.fast).map((m) => m.model), ...Object.keys(overrides)]);
  async function save(rate?: TodoUsageRate, undoing = false) {
    if (busy || owner !== credentialOwner()) return;
    const next: TodoUsagePrices = { ...prices };
    if (model) {
      next.models = rate ? { ...overrides, [model]: rate } : { ...overrides };
      if (!rate) delete next.models[model];
    } else {
      next.default = rate;
    }
    setBusy(true);
    setFailed(false);
    try {
      const value = await saveUsagePrices(target, next);
      if (owner === credentialOwner()) {
        setTable(value);
        setUndo(undoing ? undefined : { model, previous: configured });
      }
    } catch {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-2 text-submeta" data-testid="task-usage-prices">
      <p>{t("task-usage.units")}</p>
      <label htmlFor={field}>{t("task-usage.rate_for")}</label>
      <SearchableSelect className="pointer-coarse:min-h-11"
        id={field} title={t("task-usage.rate_for")} placeholder={t("task-usage.default_rate")}
        value={model} options={[...choices].filter(Boolean).map((value) => ({ value, label: value }))}
        onChange={(next) => { choose(next); setFailed(false); }} disabled={busy}
      />
      <form key={JSON.stringify([model, configured])} className="grid grid-cols-2 gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          const values = new FormData(event.currentTarget);
          void save({
            input: Number(values.get("input")), output: Number(values.get("output")),
            cache_read: Number(values.get("cache_read")), cache_write: Number(values.get("cache_write")),
            cache_write_1h: values.get("cache_write_1h") ? Number(values.get("cache_write_1h")) : undefined,
          });
        }}
      >
        {([
          ["input", t("task-usage.input")], ["output", t("task-usage.output")], ["cache_read", t("task-usage.read")],
          ["cache_write", t("task-usage.write")], ["cache_write_1h", t("task-usage.long_rate")],
        ] as const).map(([name, label]) => (
          <label key={name} className="flex min-w-0 flex-col gap-1">
            {label}
            <input type="number" name={name} min={0} max={1_000_000} step="any" required={name !== "cache_write_1h"}
              defaultValue={shown?.[name]} disabled={busy} className={`${settingsFieldClass} w-full tabular-nums`} />
          </label>
        ))}
        <div className="col-span-2 flex flex-wrap gap-2">
          <Button type="submit" className="pointer-coarse:min-h-11" size="sm" tone="primary" busy={busy}>{t("task-usage.save")}</Button>
          {configured && (
            <Button size="sm" className="pointer-coarse:min-h-11" disabled={busy} onClick={() => void save()}>{t("task-usage.reset")}</Button>
          )}
          {undo && undo.model === model && (
            <Button size="sm" className="pointer-coarse:min-h-11" disabled={busy} onClick={() => void save(undo.previous, true)}>
              {t("task-usage.undo")}
            </Button>
          )}
        </div>
      </form>
      {failed && <p role="alert" className="text-orange">{t("task-usage.save_failed")}</p>}
    </div>
  );
}
