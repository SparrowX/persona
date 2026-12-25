import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { changeUsage, refreshUsage, startPlacementUsage, subscribeUsage, usageSnapshot } from "../../lib/ui-placement-usage";
import type { UIPlacementUsagePolicy } from "../../lib/ui-placement-usage-wire";
import { Button } from "../../ui/atoms";
import { Row, RowConfirm, RowFailed, Switch } from "../settings/SettingsParts";

export function PlacementUsageRows() {
  useEffect(() => {
    startPlacementUsage();
  }, []);
  const sources = useSyncExternalStore(subscribeUsage, usageSnapshot, usageSnapshot);
  return sources.map(({ owner, policy, saving, failed }) => {
    const key = JSON.stringify([owner.kind, owner.hub_scope, owner.manager_id]);
    const label = owner.kind === "hub_public"
      ? t("settings-v2.usage_shared")
      : t("settings-v2.usage_private");
    if (failed) {
      return (
        <RowFailed
          key={key}
          text={`${label} · ${t("settings-v2.usage_failed")}`}
          retry={t("settings-v2.usage_retry")}
          onRetry={refreshUsage}
        />
      );
    }
    return policy ? <UsageControls key={key} policy={policy} saving={saving} label={label} /> : null;
  });
}

function UsageControls({ policy, saving, label }: { policy: UIPlacementUsagePolicy; saving: boolean; label: string }) {
  const [confirm, setConfirm] = useState<number>();
  const [cleared, setCleared] = useState<number>();
  const open = confirm === policy.generation;
  const anchor = policy.owner.kind === "hub_public" ? "placement-usage-shared" : "placement-usage-private";

  async function clear() {
    if (!open) return;
    setConfirm(undefined);
    const next = await changeUsage(policy, "clear");
    if (next) setCleared(next.generation);
  }

  return (
    <Row label={label} hint={t("settings-v2.usage_hint")} wrapLabel wrapHint stackOnNarrow anchor={anchor}>
      <div className="flex w-full flex-wrap items-center justify-end gap-2 sm:w-auto sm:flex-nowrap">
        {cleared === policy.generation && (
          <span role="status" className="text-submeta font-medium whitespace-nowrap text-green">
            {t("settings-v2.usage_cleared")}
          </span>
        )}
        <RowConfirm
          open={open}
          trigger={
            <Button tone="quiet" size="sm" disabled={saving} onClick={() => setConfirm(policy.generation)}>
              {t("settings-v2.usage_clear")}
            </Button>
          }
          confirm={t("settings-v2.usage_confirm")}
          busy={saving}
          onCancel={() => setConfirm(undefined)}
          onConfirm={() => void clear()}
        />
        <Switch
          label={label}
          on={policy.enabled}
          disabled={saving || open}
          onChange={(on) => {
            setCleared(undefined);
            void changeUsage(policy, on);
          }}
        />
      </div>
    </Row>
  );
}
