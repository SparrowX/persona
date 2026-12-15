import { useEffect, useState } from "react";
import { readUsagePrices, saveUsagePrices, type UsageManager } from "../../features/tasks/usage";
import { t } from "../../i18n";
import { credentialOwner } from "../../lib/api";
import type { TodoUsageModel, TodoUsagePrices, TodoUsagePriceTable } from "../../lib/todo-usage-wire";
import { Button, Spinner } from "../../ui/atoms";
import { UsageRateSettings } from "../settings/UsageRateSettings";

export function TaskUsagePrices({ target, models }: { target: UsageManager; models: TodoUsageModel[] }) {
  const { manager, owner } = target;
  const [table, setTable] = useState<TodoUsagePriceTable>();
  const [failed, setFailed] = useState(false);
  const [attempt, reload] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    void readUsagePrices({ manager, owner }, ac.signal).then(
      (value) => {
        if (!ac.signal.aborted && credentialOwner() === owner) setTable(value);
      },
      () => { if (!ac.signal.aborted) setFailed(true); },
    );
    return () => ac.abort();
  }, [manager, owner, attempt]);

  function retry() {
    setFailed(false);
    reload((previous) => previous + 1);
  }

  async function save(prices: TodoUsagePrices) {
    if (owner !== credentialOwner()) return false;
    const value = await saveUsagePrices(target, prices);
    if (owner !== credentialOwner()) return false;
    setTable(value);
    return true;
  }

  if (!table) {
    if (!failed) return <Spinner />;
    return (
      <Button icon="retry" className="pointer-coarse:min-h-11" size="sm" onClick={retry}>{t("tasks-core.retry")}</Button>
    );
  }

  const standardModels = models.filter((m) => !m.fast).map((m) => m.model);
  return <UsageRateSettings table={table} models={standardModels} onSave={save} />;
}
