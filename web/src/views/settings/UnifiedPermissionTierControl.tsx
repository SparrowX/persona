import { useState } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle } from "../../lib/agent-permission-copy";
import { BYPASS_MODE, bypassWarning } from "../../lib/session-actions";
import { Button, cx, Dialog } from "../../ui/atoms";

export const UNIFIED_PERMISSION_TIERS = ["default", "acceptEdits", "auto", BYPASS_MODE] as const;
export const LEGACY_THREE_TIERS: readonly UnifiedPermissionTier[] = ["default", "auto", BYPASS_MODE];
export type UnifiedPermissionTier = (typeof UNIFIED_PERMISSION_TIERS)[number];

/** Filter selectable tiers to those the manager supports:
 * - Current managers advertise `permission_tiers` explicitly.
 * - Intermediate 4-tier managers emit `permission_tier_explicit` without `permission_tiers`.
 * - Older 3-tier managers emit neither, so they show the 3 tiers they accept unless the current tier is already `acceptEdits`. */
export function selectablePermissionTiers(
  advertised?: readonly string[],
  opts?: { currentTier?: UnifiedPermissionTier; hasExplicitField?: boolean },
): readonly UnifiedPermissionTier[] {
  if (advertised && advertised.length > 0) {
    const filtered = UNIFIED_PERMISSION_TIERS.filter((tier) => advertised.includes(tier));
    if (filtered.length > 0) return filtered;
  }
  if (opts?.hasExplicitField || opts?.currentTier === "acceptEdits") {
    return UNIFIED_PERMISSION_TIERS;
  }
  return LEGACY_THREE_TIERS;
}

const DETAIL_KEYS: Record<UnifiedPermissionTier, string> = {
  default: "settings-agent-permissions.unified_ask_detail",
  acceptEdits: "settings-agent-permissions.unified_accept_edits_detail",
  auto: "settings-agent-permissions.unified_auto_detail",
  [BYPASS_MODE]: "settings-agent-permissions.unified_full_detail",
};

export function normalizePermissionTier(raw?: string): UnifiedPermissionTier {
  switch ((raw ?? "").trim().toLowerCase()) {
    case "acceptedits":
      return "acceptEdits";
    case "auto":
      return "auto";
    case "bypasspermissions":
    case "bypass":
    case "danger":
    case "full":
    case "autonomous":
      return BYPASS_MODE;
    default:
      return "default";
  }
}

interface UnifiedPermissionTierControlProps {
  tier: UnifiedPermissionTier;
  /** Selectable tiers supported by the answering manager (defaults to all four canonical tiers). */
  tiers?: readonly UnifiedPermissionTier[];
  /** Whether the tier is explicitly persisted on the server; when false, even the pre-highlighted tier can be saved explicitly. */
  explicit?: boolean;
  busy: boolean;
  onSave: (tier: UnifiedPermissionTier, confirmFullAccess: boolean) => void;
}

/**
 * Single authoritative global permission selector for Persona
 * (Ask per request / Auto accept edits / Auto / Full access; 3 tiers on older 3-tier managers).
 * Escalating to Full access (bypassPermissions) requires an explicit second-step owner confirmation dialog.
 */
export function UnifiedPermissionTierControl({ tier, tiers = UNIFIED_PERMISSION_TIERS, explicit = true, busy, onSave }: UnifiedPermissionTierControlProps) {
  const [confirmOpen, setConfirmOpen] = useState(false);

  const choose = (next: UnifiedPermissionTier) => {
    if (busy || (explicit && next === tier)) return;
    if (next === BYPASS_MODE) {
      setConfirmOpen(true);
      return;
    }
    onSave(next, false);
  };

  return (
    <div className="px-4 pb-4 pt-3" data-testid="unified-permission-tier">
      <p className="mb-3 text-label text-ink-2">{t("settings-agent-permissions.unified_scope")}</p>
      {!explicit && (
        <div
          data-testid="unified-permission-tier-unpersisted"
          className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-inset px-3 py-2 text-submeta text-ink-2"
        >
          <span>{t("settings-agent-permissions.unified_unpersisted_hint")}</span>
          <Button
            tone="secondary"
            size="sm"
            busy={busy}
            disabled={busy}
            testId="unified-permission-tier-apply-default"
            onClick={() => choose(tier)}
          >
            {t("settings-agent-permissions.unified_unpersisted_action", { mode: agentApprovalModeTitle(tier) })}
          </Button>
        </div>
      )}
      <fieldset className="min-w-0 space-y-2" disabled={busy}>
        <legend className="sr-only">{t("settings-agent-permissions.unified_title")}</legend>
        {tiers.map((option) => (
          <label
            key={option}
            data-testid={`unified-permission-tier-${option}`}
            className={cx(
              "flex min-w-0 cursor-pointer items-start gap-2.5 rounded-control border px-3 py-2.5 transition-colors hover:bg-hover",
              "has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent",
              tier === option ? "border-accent bg-accent-tint" : "border-line bg-surface",
            )}
          >
            <input
              type="radio"
              name="persona-permission-tier"
              value={option}
              checked={tier === option}
              disabled={busy}
              onClick={() => { if (!explicit && option === tier) choose(option); }}
              onChange={() => choose(option)}
              className="mt-0.5 size-4 shrink-0 accent-[var(--accent)]"
            />
            <span className="min-w-0">
              <span className="block text-label font-semibold text-ink">{agentApprovalModeTitle(option)}</span>
              <span className="mt-0.5 block text-submeta text-ink-2">{t(DETAIL_KEYS[option])}</span>
            </span>
          </label>
        ))}
      </fieldset>
      {tier === BYPASS_MODE && (
        <p className="mt-3 text-submeta text-orange">{bypassWarning()}</p>
      )}
      <Dialog
        open={confirmOpen}
        onClose={() => { if (!busy) setConfirmOpen(false); }}
        title={t("settings-agent-permissions.unified_full_confirm_title")}
        width={480}
        footer={
          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button tone="quiet" disabled={busy} onClick={() => setConfirmOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              tone="primary"
              busy={busy}
              disabled={busy}
              testId="unified-full-access-confirm-submit"
              onClick={() => {
                setConfirmOpen(false);
                onSave(BYPASS_MODE, true);
              }}
            >
              {t("settings-agent-permissions.unified_full_confirm_action")}
            </Button>
          </div>
        }
      >
        <div className="space-y-3" data-unified-full-access-confirm="">
          <p className="text-meta leading-relaxed text-ink-2">
            {t("settings-agent-permissions.unified_full_confirm_intro")}
          </p>
          <ul className="list-disc space-y-2 rounded-card border border-line bg-inset py-3 pr-3.5 pl-7 text-submeta leading-relaxed text-ink-2">
            <li>{t("settings-agent-permissions.unified_full_confirm_boundary_secrets")}</li>
            <li>{t("settings-agent-permissions.unified_full_confirm_boundary_readonly")}</li>
            <li>{t("settings-agent-permissions.unified_full_confirm_boundary_downgrade")}</li>
          </ul>
        </div>
      </Dialog>
    </div>
  );
}
