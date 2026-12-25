// Lazy-loaded Session Insights popover opened from ContextMeter (#12541, #13054).
// Shows context window usage with stacked ContextBreakdown bar (exact/~estimated badge, auto-compact marker,
// top consumer hint), cumulative session token & cache summary, per-model breakdown, performance metrics
// (turn duration, tok/s, TTFT), and one-click /compact.
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { api, errorText, sessionPath } from "../../lib/api";
import { COMPACT_FEATURE, compactBody, compactPath } from "../../lib/compaction";
import { contextHint } from "../../lib/context-notes";
import { contextTier, contextTooltip, currentContextTokens, type ContextTier } from "../../lib/context-usage";
import { useFeed } from "../../lib/feed";
import { useSessionInsightsLab } from "../../lib/session-insights-lab";
import {
  buildSessionInsights,
  compactActionSupport,
  dominantContextConsumer,
  formatHitRate,
  formatLatencyMs,
  unattributedContextTokens,
  type CompactDisabledReason,
  type ContextBreakdownKey,
  type DominantContextConsumer,
  type SessionContextBreakdown,
} from "../../lib/session-insights";
import { hubHas, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { formatRate, type RateHistory } from "../../lib/token-rate";
import { formatTokens } from "../../lib/tokens";
import type { ContextBreakdown, Item, Session } from "../../lib/types";
import { workDuration } from "../../lib/work-groups";
import { cx, EASE, toast } from "../../ui/atoms";
import { buildContextInspector, type ContextDetail, type InspectorBucketKey, type InspectorBreakdown } from "../../lib/context-inspector";
import { COMPACT_WINDOW_APPLY_GLOBAL, COMPACT_WINDOW_OVERRIDE, projectCompactWindow } from "./compact-window-placements";
import { ContextInspector, formatShare, inspectorColor, inspectorLabel } from "./ContextInspector";
import { modelLabel } from "../../lib/session-models";
import { ContextUsageBar } from "../../ui/ContextUsageBar";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { placeMenu, useEscapeClose, useModalFocus } from "../../ui/overlay";

const COMPACT_REQUESTED = "persona:compact-requested";
const POPOVER_WIDTH = 440;
const NARROW_WIDTH = 400;
const POPOVER_MAX_HEIGHT = "min(76vh, 580px)";
const EMPTY_ITEMS: readonly Item[] = [];
const FOLD_HEADER = "flex w-full min-w-0 items-center gap-1.5 rounded-control font-medium text-ink-2 hover:text-ink [@media(pointer:coarse)]:min-h-11";
const TIER_TEXT: Record<ContextTier, string> = { ok: "text-ink", warn: "text-orange", danger: "text-orange" };

interface CompactWindowState {
  override: number | null;
  global: number;
  inherits_global?: boolean;
  supported: boolean;
  launcher?: string;
  model?: string;
}

interface CompactWindowPreset {
  key: string;
  value: number | null;
  isDefault?: boolean;
}

const TRACKED_COMPACT_WINDOW_PRESETS: readonly CompactWindowPreset[] = [
  { key: "global", value: null },
  { key: "200000", value: 200_000 },
  { key: "400000", value: 400_000 },
  { key: "600000", value: 600_000 },
  { key: "0", value: 0 },
];

const ORDINARY_COMPACT_WINDOW_PRESETS: readonly CompactWindowPreset[] = [
  { key: "200000", value: 200_000 },
  { key: "400000", value: 400_000 },
  { key: "600000", value: 600_000 },
  { key: "0", value: null, isDefault: true },
];

function isCompactWindowState(v: unknown): v is CompactWindowState {
  if (!v || typeof v !== "object") return false;
  const o = v as Record<string, unknown>;
  return typeof o.supported === "boolean" && typeof o.global === "number";
}

function compactWindowValueLabel(value: number): string {
  return value === 0 ? t("chat-sessioninsights.compact_window_launcher_default") : formatTokens(value);
}

type OverviewKey = InspectorBucketKey | ContextBreakdownKey;
type OverviewBreakdown = InspectorBreakdown | SessionContextBreakdown;
const overviewLabel = (key: OverviewKey) => inspectorLabel(key);
const inspectorKey = (key: OverviewKey, split: boolean): InspectorBucketKey =>
  !split && (key === "conversation" || key === "tool_outputs") ? "turns_and_outputs" : key;

export interface SessionInsightsPopoverProps {
  anchor: RefObject<HTMLElement | null>;
  session: Session;
  items?: readonly Item[];
  hasUnloadedHistory?: boolean;
  assistant?: boolean;
  onCompact?: () => boolean | void | Promise<boolean | void | unknown>;
  compactBlocked?: boolean;
  compactBusy?: boolean;
  onClose: () => void;
  onJumpToItem?: (id: string) => void;
  /** Optional overrides for tests. */
  rateHistory?: RateHistory | null;
  breakdown?: ContextBreakdown | null;
  ttftMs?: number | null;
}

async function requestAssistantCompaction(session: Session): Promise<boolean> {
  try {
    await api(compactPath(session.session_id), { method: "POST", json: compactBody(session.machine_id) });
    window.dispatchEvent(new CustomEvent(COMPACT_REQUESTED, { detail: { mid: session.machine_id, sid: session.session_id } }));
    return true;
  } catch (e) {
    toast(t("assistant-assistantchat.compact_start_failed", { error: errorText(e) }), "error");
    return false;
  }
}

const COMPACT_DISABLED_REASON_KEYS: Record<CompactDisabledReason, string> = {
  compacting: "chat-sessioninsights.compact_disabled_compacting",
  busy: "chat-sessioninsights.compact_disabled_busy",
  routed: "chat-sessioninsights.compact_disabled_routed",
  blocked: "chat-sessioninsights.compact_disabled_blocked",
};

function topConsumerOptimizationHint(
  consumer: DominantContextConsumer<OverviewKey>,
  opts: { supported: boolean; disabled: boolean; assistant: boolean },
): string {
  if (consumer.kind === "unattributed") {
    return t("chat-sessioninsights.breakdown_hint_unattributed");
  }
  const { key } = consumer;
  if (key === "conversation" || key === "tool_outputs" || key === "turns_and_outputs") {
    if (opts.supported && !opts.disabled) return t("chat-sessioninsights.breakdown_hint_compact_ready");
    if (opts.supported) return t("chat-sessioninsights.breakdown_hint_compact_wait");
    return t("chat-sessioninsights.breakdown_hint_compact_unavailable");
  }
  if (key === "tools_and_mcp") {
    return t(opts.assistant
      ? "chat-sessioninsights.breakdown_hint_inspect_tools_assistant"
      : "chat-sessioninsights.breakdown_hint_inspect_tools");
  }
  if (key === "injections") return t("chat-sessioninsights.breakdown_hint_inspect_injections");
  return t("chat-sessioninsights.breakdown_hint_inspect_system");
}

function StackedBreakdownBar({ breakdown, onSelect, lab, current = 0 }: {
  current?: number;
  breakdown: OverviewBreakdown;
  onSelect: (key: OverviewKey) => void;
  lab?: boolean;
}) {
  // Represent any positive unaccounted gap (e.g. streaming or unloaded history) as a neutral gray segment.
  const missing = unattributedContextTokens(breakdown, current);
  const missingShare = missing > 0 && breakdown.totalTokens > 0 ? (missing / breakdown.totalTokens) * 100 : 0;
  const missingLabel = t("chat-sessioninsights.breakdown_unattributed");
  const missingTitle = missing > 0
    ? `${missingLabel}: ${formatTokens(missing)} (${formatShare(missingShare)})`
    : undefined;
  const markerShare = breakdown.autoCompactShare !== null ? Math.min(99, Math.max(1, breakdown.autoCompactShare)) : null;
  const markerLabel =
    breakdown.autoCompactThreshold !== null && breakdown.autoCompactShare !== null
      ? t("chat-sessioninsights.breakdown_auto_compact_at", {
          tokens: formatTokens(breakdown.autoCompactThreshold),
          percent: Math.round(breakdown.autoCompactShare),
        })
      : undefined;

  return (
    <div className={cx("relative w-full", lab ? "h-2.5" : "h-2")} data-insights-stacked-bar>
      <div className="flex h-full w-full overflow-hidden rounded-full bg-hover-2">
        {breakdown.segments.map((seg) => {
          if (seg.unavailable || seg.tokens <= 0 || seg.windowShare <= 0) return null;
          const label = overviewLabel(seg.key);
          const tokText = breakdown.source === "estimated"
            ? t("chat-sessioninsights.breakdown_estimated_tokens", { tokens: formatTokens(seg.tokens) })
            : formatTokens(seg.tokens);
          return (
            <button
              type="button"
              onClick={() => onSelect(seg.key)}
              aria-label={label}
              key={seg.key}
              data-breakdown-segment={seg.key}
              title={`${label}: ${tokText} (${formatShare(seg.windowShare)})`}
              className="h-full shrink-0 cursor-pointer first:rounded-l-full last:rounded-r-full border-r-2 border-surface hover:brightness-125 focus-visible:outline focus-visible:outline-2 focus-visible:outline-ink motion-safe:transition-[width] motion-safe:duration-300"
              style={{ width: `${seg.windowShare}%`, backgroundColor: inspectorColor(seg.key), transitionTimingFunction: EASE }}
            />
          );
        })}
        {missing > 0 && (
          <span
            data-inspector-unattributed
            aria-label={missingTitle}
            title={missingTitle}
            className="h-full shrink-0 first:rounded-l-full last:rounded-r-full bg-ink-3"
            style={{ width: `${missingShare}%` }}
          />
        )}
      </div>
      {markerShare !== null && markerLabel && (
        <span
          role="img"
          aria-label={markerLabel}
          title={markerLabel}
          data-breakdown-compact-marker
          className="pointer-events-auto absolute -top-0.5 -bottom-0.5 w-0.5 -translate-x-1/2 rounded-full bg-ink"
          style={{ left: `${markerShare}%` }}
        />
      )}
    </div>
  );
}

function BreakdownList({
  breakdown,
  onSelect,
  lab,
  unattributedTokens = 0,
  compactSupported = false,
  compactDisabled = false,
  assistant = false,
}: {
  breakdown: OverviewBreakdown;
  onSelect: (key: OverviewKey) => void;
  lab?: boolean;
  unattributedTokens?: number;
  compactSupported?: boolean;
  compactDisabled?: boolean;
  assistant?: boolean;
}) {
  const estimated = breakdown.source === "estimated";
  const dominant = dominantContextConsumer(breakdown, unattributedTokens);
  const isUnattributedTop = dominant?.kind === "unattributed";
  const formatCatTokens = (n: number) =>
    estimated ? t("chat-sessioninsights.breakdown_estimated_tokens", { tokens: formatTokens(n) }) : formatTokens(n);
  const unattributedShare = unattributedTokens > 0 && breakdown.totalTokens > 0
    ? (unattributedTokens / breakdown.totalTokens) * 100
    : null;
  const optimizationHint = dominant && breakdown.totalTokens > 0
    ? topConsumerOptimizationHint(dominant, { supported: compactSupported, disabled: compactDisabled, assistant })
    : null;

  const rows = (
    <>
      {breakdown.segments.map((seg) => {
        const unavailable = Boolean(seg.unavailable);
        const isTop = !unavailable && dominant?.kind === "category" && dominant.key === seg.key;
        const dot = (
          <span
            aria-hidden
            className="size-2 shrink-0 rounded-full"
            style={{ backgroundColor: inspectorColor(seg.key) }}
          />
        );
        return (
          <div key={seg.key} className={lab ? undefined : "flex items-center justify-between gap-2"} data-breakdown-row={seg.key}>
            <button
              type="button"
              onClick={() => onSelect(seg.key)}
              className={cx(
                "flex w-full items-center gap-2 text-left hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent",
                lab ? "min-h-9 rounded-lg px-2 py-1.5 transition-colors" : "justify-between rounded px-1",
              )}
            >
              {lab ? (
                <>
                  {dot}
                  <span className={cx("min-w-0 flex-1 truncate", isTop ? "font-medium text-ink" : "text-ink-2")}>
                    {overviewLabel(seg.key)}
                  </span>
                </>
              ) : (
                <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
                  {dot}
                  <span className={cx("truncate", isTop && "font-medium text-ink")}>{overviewLabel(seg.key)}</span>
                </span>
              )}
              {unavailable ? (
                <span className={cx("shrink-0 text-ink-3", lab && "text-submeta")} data-breakdown-unavailable>
                  {t("chat-sessioninsights.breakdown_not_reported")}
                </span>
              ) : lab ? (
                <>
                  <span className="shrink-0 font-medium text-ink">{formatCatTokens(seg.tokens)}</span>
                  {breakdown.totalTokens > 0 && (
                    <span className="w-9 shrink-0 text-right text-ink-3">{formatShare(seg.windowShare)}</span>
                  )}
                </>
              ) : (
                <span className="shrink-0 text-ink">
                  <span className="font-medium">{formatCatTokens(seg.tokens)}</span>
                  {breakdown.totalTokens > 0 && (
                    <span className="ml-1 text-ink-3">{formatShare(seg.windowShare)}</span>
                  )}
                </span>
              )}
              <Icon
                name={lab ? "chevronRight" : "chevron"}
                size={12}
                className={cx("shrink-0 text-ink-3", !lab && "-rotate-90")}
              />
            </button>
          </div>
        );
      })}

      {unattributedTokens > 0 && (
        <div
          className={cx("flex items-center gap-2", lab ? "min-h-8 px-2 py-1" : "justify-between px-1")}
          title={t("chat-sessioninsights.breakdown_unattributed_hint")}
          data-breakdown-row="unattributed"
        >
          {lab ? (
            <>
              <span aria-hidden className="size-2 shrink-0 rounded-full bg-ink-3" />
              <span className={cx("min-w-0 flex-1 truncate", isUnattributedTop ? "font-medium text-ink" : "text-ink-3")}>
                {t("chat-sessioninsights.breakdown_unattributed")}
              </span>
              <span className="shrink-0 font-medium text-ink-2">{formatTokens(unattributedTokens)}</span>
              {unattributedShare !== null && (
                <span className="w-9 shrink-0 text-right text-ink-3">{formatShare(unattributedShare)}</span>
              )}
              <span aria-hidden className="w-3 shrink-0" />
            </>
          ) : (
            <>
              <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
                <span aria-hidden className="size-2 shrink-0 rounded-full bg-ink-3" />
                <span className={cx("truncate", isUnattributedTop && "font-medium text-ink")}>
                  {t("chat-sessioninsights.breakdown_unattributed")}
                </span>
              </span>
              <span className="shrink-0 text-ink-2">
                <span className="font-medium">{formatTokens(unattributedTokens)}</span>
                {unattributedShare !== null && (
                  <span className="ml-1 text-ink-3">{formatShare(unattributedShare)}</span>
                )}
              </span>
            </>
          )}
        </div>
      )}

      {breakdown.freeTokens !== null && (
        <div
          className={cx("flex items-center gap-2", lab ? "min-h-8 px-2 py-1" : "justify-between px-1")}
          data-breakdown-row="free"
        >
          {lab ? (
            <>
              <span aria-hidden className="size-2 shrink-0 rounded-full border border-line-strong bg-hover-2" />
              <span className="min-w-0 flex-1 truncate text-ink-3">{t("chat-sessioninsights.breakdown_free")}</span>
              <span className="shrink-0 font-medium text-ink-2">{formatTokens(breakdown.freeTokens)}</span>
              {breakdown.freeShare !== null && (
                <span className="w-9 shrink-0 text-right text-ink-3">{formatShare(breakdown.freeShare)}</span>
              )}
              <span aria-hidden className="w-3 shrink-0" />
            </>
          ) : (
            <>
              <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
                <span aria-hidden className="size-2 shrink-0 rounded-full border border-line-strong bg-hover-2" />
                <span className="truncate">{t("chat-sessioninsights.breakdown_free")}</span>
              </span>
              <span className="shrink-0 text-ink-2">
                <span className="font-medium">{formatTokens(breakdown.freeTokens)}</span>
                {breakdown.freeShare !== null && (
                  <span className="ml-1 text-ink-3">{formatShare(breakdown.freeShare)}</span>
                )}
              </span>
            </>
          )}
        </div>
      )}

      {breakdown.autoCompactThreshold !== null && (
        <div
          className={cx(
            "mt-1 flex items-center gap-2 border-t border-line text-submeta",
            lab ? "px-2 pt-2" : "justify-between pt-1.5",
          )}
          data-breakdown-auto-compact
        >
          {lab ? (
            <>
              <span aria-hidden className="inline-block h-2.5 w-0.5 shrink-0 rounded-full bg-ink" />
              <span className="min-w-0 flex-1 truncate text-ink-3">{t("chat-sessioninsights.breakdown_auto_compact")}</span>
              <span className="shrink-0 font-medium text-ink-2">{formatTokens(breakdown.autoCompactThreshold)}</span>
              {breakdown.autoCompactShare !== null && (
                <span className="w-9 shrink-0 text-right text-ink-3">{formatShare(breakdown.autoCompactShare)}</span>
              )}
              <span aria-hidden className="w-3 shrink-0" />
            </>
          ) : (
            <>
              <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
                <span aria-hidden className="inline-block h-2.5 w-0.5 shrink-0 rounded-full bg-ink" />
                <span className="truncate">{t("chat-sessioninsights.breakdown_auto_compact")}</span>
              </span>
              <span className="shrink-0 font-medium text-ink-2">
                {formatTokens(breakdown.autoCompactThreshold)}
                {breakdown.autoCompactShare !== null && (
                  <span className="ml-1 font-normal text-ink-3">{formatShare(breakdown.autoCompactShare)}</span>
                )}
              </span>
            </>
          )}
        </div>
      )}
    </>
  );

  const dominantKey = dominant ? (dominant.kind === "unattributed" ? "unattributed" : dominant.key) : null;
  const dominantLabel = dominant
    ? (dominant.kind === "unattributed" ? t("chat-sessioninsights.breakdown_unattributed") : overviewLabel(dominant.key))
    : null;
  const topConsumerRow = dominant && dominantKey && dominantLabel && breakdown.totalTokens > 0 && (
    <div
      data-breakdown-top-consumer={dominantKey}
      className={cx(
        "flex flex-col gap-1 border-t border-line text-submeta",
        lab ? "mt-1 px-2 pt-2 text-ink-3" : "mt-1.5 pt-1.5 text-ink-2",
      )}
    >
      <div className="flex items-center gap-1.5">
        <span
          aria-hidden
          className={cx("size-2 shrink-0 rounded-full", dominant.kind === "unattributed" && "bg-ink-3")}
          style={dominant.kind === "category" ? { backgroundColor: inspectorColor(dominant.key) } : undefined}
        />
        <span className={cx("min-w-0", lab && "truncate")}>
          {t("chat-sessioninsights.breakdown_top_consumer", {
            category: dominantLabel,
            percent: Math.round(dominant.usedShare),
          })}
        </span>
      </div>
      {optimizationHint && (
        <p
          data-breakdown-optimization-hint={dominantKey}
          className="pl-3.5 text-submeta leading-relaxed text-ink-3"
        >
          {optimizationHint}
        </p>
      )}
    </div>
  );

  if (lab) {
    return (
      <div className="flex flex-col gap-0.5 tabular-nums" data-insights-breakdown>
        {rows}
        {topConsumerRow}
      </div>
    );
  }

  return (
    <div className="rounded-lg bg-inset px-2.5 py-2" data-insights-breakdown>
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <span className="font-medium text-ink-2">{t("chat-sessioninsights.breakdown_section")}</span>
        <div className="flex shrink-0 items-center gap-1">
          {breakdown.partial && (
            <span data-breakdown-partial className="rounded-chip bg-hover-2 px-1.5 py-0.5 text-submeta text-ink-3">
              {t("chat-sessioninsights.breakdown_partial")}
            </span>
          )}
          <span
            data-breakdown-source={breakdown.source}
            className={cx(
              "shrink-0 rounded-chip px-1.5 py-0.5 text-submeta font-medium",
              estimated ? "bg-hover-2 text-ink-3" : "bg-green-tint text-green",
            )}
          >
            {t(estimated ? "chat-sessioninsights.breakdown_source_estimated" : "chat-sessioninsights.breakdown_source_exact")}
          </span>
        </div>
      </div>
      <div className="flex flex-col gap-1 tabular-nums">{rows}</div>
      {topConsumerRow}
    </div>
  );
}

export function SessionInsightsPopover({
  anchor,
  session,
  items = EMPTY_ITEMS,
  hasUnloadedHistory = false,
  assistant,
  onCompact,
  compactBlocked,
  compactBusy,
  onClose,
  onJumpToItem,
  rateHistory,
  breakdown,
  ttftMs,
}: SessionInsightsPopoverProps) {
  const isAssistant = Boolean(assistant ?? session.assistant);
  const lab = useSessionInsightsLab();
  const cardRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const compactReasonId = useId();
  const [selected, setSelected] = useState<InspectorBucketKey | null>(null);
  const path = sessionPath(session.machine_id, session.session_id) + "/context-detail";
  const [response, setResponse] = useState<{ path: string; detail?: ContextDetail }>();
  const detail = response?.path === path ? response.detail : undefined;
  const expanded = selected !== null;
  const compactWindowBase = isAssistant && session.session_id
    ? `/assistant/conversations/${encodeURIComponent(session.session_id)}/compact-window`
    : "";
  const compactWindowQuery = session.machine_id ? `?machine_id=${encodeURIComponent(session.machine_id)}` : "";
  const compactWindowPath = compactWindowBase ? compactWindowBase + compactWindowQuery : "";
  const compactWindowKey = `${compactWindowPath}\n${session.launcher ?? ""}\n${session.model ?? ""}\n${session.model_pick?.launcher ?? ""}\n${session.model_pick?.model ?? ""}`;
  const [compactWindowResp, setCompactWindowResp] = useState<{ key: string; state?: CompactWindowState }>();
  const [compactWindowSaving, setCompactWindowSaving] = useState(false);
  const [compactingNow, setCompactingNow] = useState(false);
  const [place, setPlace] = useState<{ left: number; top: number; width: number } | null>(null);
  const publicPlacements = usePublicUIPlacements();
  const compactWindowFormFactor: UIPlacementFormFactor = (place?.width ?? POPOVER_WIDTH) < NARROW_WIDTH ? "compact" : "regular";
  const compactWindowPlacement = useMemo(
    () => projectCompactWindow(publicPlacements, compactWindowFormFactor),
    [publicPlacements, compactWindowFormFactor],
  );
  const compactWindow = compactWindowResp?.key === compactWindowKey ? compactWindowResp.state : undefined;
  const showCompactWindow = Boolean(isAssistant && compactWindowPlacement.override && compactWindow?.supported);
  useEffect(() => {
    const controller = new AbortController();
    void api<ContextDetail>(path, { signal: controller.signal }).then(
      detail => { if (!controller.signal.aborted) setResponse({ path, detail }); },
      () => { if (!controller.signal.aborted) setResponse({ path }); },
    );
    return () => controller.abort();
  }, [path]);
  useEffect(() => {
    if (!compactWindowPath || !compactWindowPlacement.override) return;
    const controller = new AbortController();
    void api<unknown>(compactWindowPath, { signal: controller.signal }).then(
      (res) => {
        if (controller.signal.aborted) return;
        setCompactWindowResp({
          key: compactWindowKey,
          state: isCompactWindowState(res) ? { ...res, override: typeof res.override === "number" ? res.override : null } : undefined,
        });
      },
      () => {
        if (!controller.signal.aborted) setCompactWindowResp({ key: compactWindowKey });
      },
    );
    return () => controller.abort();
  }, [compactWindowPath, compactWindowKey, compactWindowPlacement.override]);

  const hubSupportsAssistantCompact = useStore((s) => hubHas(s.features, COMPACT_FEATURE));
  const routed = useFeed((s) => Boolean(s.routes[session.session_id]));
  const insights = useMemo(
    () => buildSessionInsights(session, items, {
      ...(rateHistory !== undefined ? { rateHistory } : {}),
      ...(breakdown !== undefined ? { breakdown } : {}),
      ...(ttftMs !== undefined ? { ttftMs } : {}),
    }),
    [session, items, rateHistory, breakdown, ttftMs],
  );
  const split = lab || insights.breakdown?.source === "exact";
  const inspector = useMemo(
    () => buildContextInspector(items, insights.breakdown, session.context_window, split, detail),
    [items, insights.breakdown, session.context_window, split, detail],
  );
  const compact = useMemo(
    () => compactActionSupport(session, {
      assistant,
      hubSupportsAssistantCompact,
      hasSendCompact: Boolean(onCompact),
      busy: compactBusy,
      blocked: compactBlocked,
      routed,
    }),
    [session, assistant, hubSupportsAssistantCompact, onCompact, compactBusy, compactBlocked, routed],
  );

  const openCategory = (key: OverviewKey) => setSelected(inspectorKey(key, split));
  useEscapeClose(true, onClose);
  useModalFocus(cardRef, !expanded);

  useEffect(() => {
    if (expanded) return;
    const down = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && !cardRef.current?.contains(target) && !anchor.current?.contains(target)) onClose();
    };
    document.addEventListener("pointerdown", down, true);
    return () => document.removeEventListener("pointerdown", down, true);
  }, [anchor, onClose, expanded]);

  useLayoutEffect(() => {
    const el = anchor.current;
    const box = cardRef.current;
    if (!el || !box) return;
    const measure = () => {
      const rect = el.getBoundingClientRect();
      const screenW = document.documentElement.clientWidth || innerWidth;
      const screenH = innerHeight;
      const at = placeMenu(rect, box.offsetHeight || 240, {
        width: POPOVER_WIDTH,
        align: "right",
        side: "top",
        screenW,
        screenH,
        gap: 8,
      });
      setPlace((prev) => (
        prev && prev.left === at.left && prev.top === at.top && prev.width === at.width
          ? prev
          : { left: at.left, top: at.top, width: at.width }
      ));
    };
    measure();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(box);
    addEventListener("resize", measure);
    addEventListener("scroll", measure, { capture: true, passive: true });
    return () => {
      observer?.disconnect();
      removeEventListener("resize", measure);
      removeEventListener("scroll", measure, { capture: true });
    };
  }, [anchor, insights, selected, lab, compact.supported, showCompactWindow, place?.width]);

  const effectiveDisabledReason: CompactDisabledReason | null = compactingNow ? "compacting" : compact.disabledReason;
  const compactDisabled = Boolean(effectiveDisabledReason);
  const compactDisabledReasonText = effectiveDisabledReason ? t(COMPACT_DISABLED_REASON_KEYS[effectiveDisabledReason]) : null;

  const triggerCompact = async () => {
    if (!compact.supported || compactDisabled) return;
    setCompactingNow(true);
    try {
      let ok = false;
      if (onCompact) {
        const res = await onCompact();
        ok = res !== false;
        if (!ok) toast(t("chat-sessioninsights.compact_failed"), "error");
      } else if (compact.mode === "assistant") {
        ok = await requestAssistantCompaction(session);
      }
      if (ok) onClose();
    } catch (e) {
      toast(t("assistant-assistantchat.compact_start_failed", { error: errorText(e) }), "error");
    } finally {
      setCompactingNow(false);
    }
  };

  const { context, tokens, performance } = insights;
  const current = currentContextTokens(session);
  const barCurrent = context?.tokens ?? current;
  const normalizedBreakdown = insights.breakdown?.source === "exact" && !inspector.buckets.some(b =>
    (b.key === "injections" || b.key === "skills") && b.tokens > 0)
    ? { ...inspector.breakdown, source: insights.breakdown.source }
    : context || current || insights.breakdown || inspector.breakdown.occupiedTokens > 0 ? inspector.breakdown : null;
  const unattributedTokens = normalizedBreakdown
    ? unattributedContextTokens(normalizedBreakdown, barCurrent)
    : 0;
  const hasAttributedSegments = Boolean(
    normalizedBreakdown?.segments.some((seg) => !seg.unavailable && seg.tokens > 0 && seg.windowShare > 0),
  );
  const showStackedBar = Boolean(
    normalizedBreakdown &&
    insights.breakdown &&
    normalizedBreakdown.totalTokens > 0 &&
    (hasAttributedSegments || unattributedTokens > 0),
  );
  const selectCompactWindow = async (next: number | null) => {
    if (!compactWindow || !compactWindowBase || compactWindowSaving || next === compactWindow.override) return;
    setCompactWindowSaving(true);
    try {
      const res = next === null
        ? await api<unknown>(compactWindowPath, { method: "DELETE" })
        : await api<unknown>(compactWindowBase, {
            method: "PUT",
            json: { machine_id: session.machine_id, override: next },
          });
      const updated: CompactWindowState = isCompactWindowState(res)
        ? { ...res, override: typeof res.override === "number" ? res.override : null }
        : { ...compactWindow, override: next };
      setCompactWindowResp({ key: compactWindowKey, state: updated });
    } catch (e) {
      toast(t("chat-sessioninsights.compact_window_save_failed", { error: errorText(e) }), "error");
    } finally {
      setCompactWindowSaving(false);
    }
  };
  const applyCompactWindowGlobal = async () => {
    if (!compactWindow || compactWindowSaving || compactWindow.override === null || !Number.isInteger(compactWindow.override)) return;
    setCompactWindowSaving(true);
    try {
      await api("/assistant", { method: "PUT", json: { main_compact_window: compactWindow.override } });
      setCompactWindowResp({ key: compactWindowKey, state: { ...compactWindow, global: compactWindow.override } });
      toast(t("chat-sessioninsights.compact_window_global_saved"));
    } catch (e) {
      toast(t("chat-sessioninsights.compact_window_save_failed", { error: errorText(e) }), "error");
    } finally {
      setCompactWindowSaving(false);
    }
  };

  const hitText = tokens ? formatHitRate(tokens.cacheHitRate) : null;
  const compactRunning = compact.running || compactingNow;
  const hasContextSection = Boolean(current || normalizedBreakdown);
  const hasBody = Boolean(hasContextSection || showCompactWindow || tokens || performance);
  const turnRates = performance?.rateSource === "turn";
  const cardWidth = place?.width ?? POPOVER_WIDTH;
  const narrow = cardWidth < NARROW_WIDTH;
  const style: CSSProperties = place
    ? {
        left: place.left,
        top: place.top,
        width: place.width,
        maxHeight: POPOVER_MAX_HEIGHT,
        animation: `pop-in 160ms ${EASE} both`,
        transformOrigin: "bottom right",
      }
    : { left: 0, top: 0, width: POPOVER_WIDTH, maxHeight: POPOVER_MAX_HEIGHT, visibility: "hidden" };

  const compactLabel = compactRunning ? t("chat-sessioninsights.compacting") : t("chat-sessioninsights.compact_action");
  const compactTitle = compactDisabledReasonText ?? (compact.mode === "agent" ? `${compactLabel} (/compact)` : compactLabel);
  const compactButton = compact.supported ? (
    <button
      type="button"
      onClick={() => void triggerCompact()}
      disabled={compactDisabled}
      title={compactTitle}
      aria-describedby={compactDisabledReasonText && !expanded ? compactReasonId : undefined}
      data-insights-compact
      data-insights-compact-disabled-reason={effectiveDisabledReason ?? undefined}
      className={cx(
        "items-center whitespace-nowrap rounded-lg border border-line bg-inset text-label font-medium text-ink transition-colors hover:bg-hover disabled:cursor-not-allowed disabled:opacity-50",
        narrow && !expanded
          ? "flex w-full justify-between gap-2 px-3 py-1.5"
          : "inline-flex shrink-0 gap-1.5 px-2.5 py-1",
      )}
    >
      <span className="inline-flex items-center gap-1.5">
        <Icon name="layers" size={13} className="shrink-0 text-ink-2" />
        <span>{compactLabel}</span>
      </span>
      {compact.mode === "agent" && <span className="font-mono text-submeta text-ink-3">/compact</span>}
    </button>
  ) : null;

  const closeButton = (
    <button
      type="button"
      onClick={onClose}
      aria-label={t("chat-sessioninsights.close")}
      title={t("chat-sessioninsights.close")}
      className="inline-flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover hover:text-ink"
      data-insights-close
    >
      <Icon name="x" size={13} stroke={2} />
    </button>
  );

  const perfItems: { key: string; label: string; value: string; dataAttr: Record<string, "" | undefined> }[] = [];
  if (performance) {
    if (performance.latestTurnDurationMs !== null) {
      perfItems.push({
        key: "duration",
        label: t("chat-sessioninsights.latest_turn"),
        value: workDuration(performance.latestTurnDurationMs),
        dataAttr: { "data-insights-duration": "" },
      });
    }
    if (performance.ttftMs != null && performance.ttftMs >= 0) {
      perfItems.push({
        key: "ttft",
        label: t("chat-sessioninsights.ttft"),
        value: formatLatencyMs(performance.ttftMs),
        dataAttr: { "data-insights-ttft": "" },
      });
    }
    if (performance.latestTokPerSec !== null) {
      perfItems.push({
        key: "speed-latest",
        label: t(turnRates ? "chat-sessioninsights.latest_turn_rate" : "chat-sessioninsights.latest_speed"),
        value: t("chat-sessioninsights.tok_per_sec", { rate: formatRate(performance.latestTokPerSec) }),
        dataAttr: { "data-insights-speed-latest": "" },
      });
    }
    if (performance.avgTokPerSec !== null) {
      perfItems.push({
        key: "speed-avg",
        label: t(turnRates ? "chat-sessioninsights.average_turn_rate" : "chat-sessioninsights.average_speed"),
        value: t("chat-sessioninsights.tok_per_sec", { rate: formatRate(performance.avgTokPerSec) }),
        dataAttr: { "data-insights-speed-avg": "" },
      });
    }
    if (performance.peakTokPerSec !== null) {
      perfItems.push({
        key: "speed-peak",
        label: t("chat-sessioninsights.peak_speed"),
        value: t("chat-sessioninsights.tok_per_sec", { rate: formatRate(performance.peakTokPerSec) }),
        dataAttr: { "data-insights-speed-peak": "" },
      });
    }
  }

  const tokenFourCol = Boolean(tokens?.hasCache && !narrow);
  const perfCount = perfItems.length;
  const perfFiveSplit = perfCount === 5 && !narrow;
  const perfGridClass = perfFiveSplit
    ? "grid gap-2 tabular-nums"
    : cx(
        "grid gap-2 tabular-nums",
        perfCount === 1
          ? "grid-cols-1"
          : perfCount === 3 && !narrow && !turnRates
            ? "grid-cols-3"
            : "grid-cols-2",
      );

  const inheritsGlobal = Boolean(compactWindow?.inherits_global);
  const compactWindowPresets = inheritsGlobal ? TRACKED_COMPACT_WINDOW_PRESETS : ORDINARY_COMPACT_WINDOW_PRESETS;
  const showApplyGlobal = Boolean(
    showCompactWindow &&
    compactWindow &&
    compactWindow.override !== null &&
    Number.isInteger(compactWindow.override) &&
    compactWindow.override !== compactWindow.global,
  );
  const hasCustomOverride = Boolean(
    showCompactWindow &&
    compactWindow &&
    compactWindow.override !== null &&
    !compactWindowPresets.some((p) => p.value === compactWindow.override) &&
    (inheritsGlobal || compactWindow.override !== 0),
  );
  const compactWindowControl = showCompactWindow && compactWindow ? (
    <section
      data-insights-compact-window
      className={cx("flex flex-col gap-1.5 rounded-lg bg-inset px-2.5 py-2", !hasContextSection && "mt-0")}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="flex min-w-0 items-center gap-1.5 font-medium text-ink-2">
          <span className="truncate">{t("chat-sessioninsights.compact_window_label")}</span>
          {hasCustomOverride && compactWindow.override !== null && (
            <span className="shrink-0 text-submeta font-normal text-ink-3 tabular-nums" data-compact-window-custom>
              {t("chat-sessioninsights.compact_window_custom", { tokens: formatTokens(compactWindow.override) })}
            </span>
          )}
        </span>
        {compactWindowPlacement.applyGlobal && showApplyGlobal && (
          <button
            type="button"
            disabled={compactWindowSaving}
            onClick={() => void applyCompactWindowGlobal()}
            data-ui-placement={COMPACT_WINDOW_APPLY_GLOBAL}
            data-compact-window-apply-global
            className="shrink-0 rounded-chip px-1.5 py-0.5 text-submeta font-medium text-accent transition-colors hover:bg-hover disabled:cursor-not-allowed disabled:opacity-50"
          >
            {t("chat-sessioninsights.compact_window_use_global")}
          </button>
        )}
      </div>
      {compactWindowPlacement.override && (
        <div className="flex flex-wrap items-center gap-1 tabular-nums" role="group" aria-label={t("chat-sessioninsights.compact_window_label")} data-compact-window-presets>
          {compactWindowPresets.map((preset) => {
            const active = preset.isDefault
              ? compactWindow.override === null || compactWindow.override === 0
              : compactWindow.override === preset.value;
            const label = preset.isDefault || preset.value === 0
              ? t("chat-sessioninsights.compact_window_launcher_default")
              : preset.value === null
                ? t("chat-sessioninsights.compact_window_global")
                : formatTokens(preset.value);
            const title = preset.value === null && !preset.isDefault
              ? t("chat-sessioninsights.compact_window_global_title", { value: compactWindowValueLabel(compactWindow.global) })
              : undefined;
            return compactWindowPlacement.override ? (
              <button
                key={preset.key}
                type="button"
                aria-pressed={active}
                title={title}
                disabled={compactWindowSaving}
                onClick={() => {
                  // An ordinary chat can store an explicit 0 while its default chip (value null) shows active:
                  // clicking it must still DELETE that override back to the inherited default (#41213).
                  if (!active || (preset.isDefault && compactWindow.override === 0)) void selectCompactWindow(preset.value);
                }}
                data-ui-placement={COMPACT_WINDOW_OVERRIDE}
                data-compact-window-option={preset.key}
                className={cx(
                  "rounded-chip border px-2 py-0.5 text-submeta transition-colors disabled:cursor-not-allowed disabled:opacity-50",
                  active
                    ? "border-line-strong bg-surface font-medium text-ink"
                    : "border-line bg-inset text-ink-3 hover:bg-hover hover:text-ink",
                )}
              >
                {label}
              </button>
            ) : null;
          })}
        </div>
      )}
      <p className="text-submeta leading-relaxed text-ink-3" data-compact-window-hint>
        {t("chat-sessioninsights.compact_window_hint")}
      </p>
    </section>
  ) : null;

  const model = session.model ? modelLabel(session.model) : tokens?.models[0]?.label;
  if (selected) {
    const pane = anchor.current?.closest("[data-chat-pane]");
    return createPortal(
      <ContextInspector key={path} data={inspector} selected={selected} loading={response?.path !== path}
        title={session.title} current={barCurrent} model={model} insights={insights} compact={compactButton}
        bar={select => context && inspector.breakdown.partial && inspector.breakdown.occupiedTokens > barCurrent
          ? <ContextUsageBar usage={context} className="h-2.5 w-full" />
          : <StackedBreakdownBar breakdown={inspector.breakdown} current={barCurrent} onSelect={select} lab />}
        onSelect={setSelected} onBack={onClose}
        onJumpToItem={onJumpToItem ? id => { onClose(); onJumpToItem(id); } : undefined} />,
      pane ?? document.body,
    );
  }

  return createPortal(
    <div
      ref={cardRef}
      role="dialog"
      aria-labelledby={titleId}
      tabIndex={-1}
      data-session-insights
      className="fixed z-50 flex flex-col overflow-hidden rounded-xl border border-line bg-surface text-label text-ink shadow-overlay outline-none"
      style={style}
    >
      <div data-insights-header className="shrink-0 border-b border-line px-4 py-3">
        <div className="flex items-center justify-between gap-2">
          <h2 id={titleId} className="min-w-0 truncate text-meta font-semibold text-ink">
            {t("chat-sessioninsights.title")}
          </h2>
          {model && <span className="min-w-0 flex-1 truncate text-submeta text-ink-3">{model}</span>}
          {!narrow && compactButton}
          {closeButton}
        </div>
        {narrow && compactButton && <div className="mt-2">{compactButton}</div>}
        {compact.supported && compactDisabledReasonText && (
          <p
            id={compactReasonId}
            data-insights-compact-reason={effectiveDisabledReason ?? undefined}
            className="mt-1.5 text-submeta text-ink-3"
          >
            {compactDisabledReasonText}
          </p>
        )}
        <button type="button" data-insights-expand onClick={() => openCategory("system_and_rules")}
          className="mt-2 flex min-h-8 w-full items-center justify-between rounded-lg bg-inset px-2.5 font-medium text-accent hover:bg-hover">
          {t("chat-sessioninsights.inspector_open")}<Icon name="chevronRight" size={14} />
        </button>
      </div>
      {hasBody && (
        <div
          data-insights-body
          className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto overscroll-contain px-4 py-3"
        >
          {hasContextSection && (
            lab ? (
              <section className="flex flex-col gap-2.5" data-insights-context>
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium text-ink-2" data-insights-context-title>
                    {t("chat-sessioninsights.context_section")}
                  </span>
                  <span className="text-submeta text-ink-3" data-insights-context-scope>
                    {t("chat-sessioninsights.context_scope_hint")}
                  </span>
                </div>
                {(context || current > 0) && (
                  <div className="flex items-baseline justify-between gap-2 tabular-nums">
                    {context ? (
                      <>
                        <div className="min-w-0 truncate">
                          <span className="text-card-title font-semibold text-ink">{formatTokens(context.tokens)}</span>
                          <span className="text-meta text-ink-3"> / {formatTokens(context.window)}</span>
                        </div>
                        <span className={cx("shrink-0 text-card-title font-semibold", TIER_TEXT[contextTier(context)])}>
                          {context.used}%
                        </span>
                      </>
                    ) : (
                      <span className="text-meta font-semibold text-ink">
                        {t("context.current_tokens", { tokens: formatTokens(current) })}
                      </span>
                    )}
                  </div>
                )}
                {showStackedBar && normalizedBreakdown ? (
                  <StackedBreakdownBar breakdown={normalizedBreakdown} current={barCurrent} onSelect={openCategory} lab />
                ) : context ? (
                  <ContextUsageBar usage={context} className="h-2 w-full" />
                ) : null}
                {normalizedBreakdown && (
                  <div className="flex items-center gap-1.5 text-submeta text-ink-3">
                    <span
                      data-breakdown-source={normalizedBreakdown.source}
                      className={cx(normalizedBreakdown.source === "exact" ? "font-medium text-green" : "text-ink-3")}
                    >
                      {t(normalizedBreakdown.source === "estimated" ? "chat-sessioninsights.breakdown_source_estimated" : "chat-sessioninsights.breakdown_source_exact")}
                    </span>
                    {normalizedBreakdown.partial && (
                      <>
                        <span aria-hidden>·</span>
                        <span data-breakdown-partial>{t("chat-sessioninsights.breakdown_partial")}</span>
                      </>
                    )}
                  </div>
                )}
                {context && contextTier(context) !== "ok" && (
                  <p className="text-submeta leading-relaxed text-orange">{contextHint(context)}</p>
                )}
                {normalizedBreakdown && (
                  <BreakdownList
                    breakdown={normalizedBreakdown}
                    onSelect={openCategory}
                    unattributedTokens={showStackedBar ? unattributedTokens : 0}
                    compactSupported={compact.supported}
                    compactDisabled={compactDisabled}
                    assistant={isAssistant}
                    lab
                  />
                )}
              </section>
            ) : (
              <section className="flex flex-col gap-2" data-insights-context>
                <div className="flex flex-col gap-0.5">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-medium text-ink-2" data-insights-context-title>
                      {t("chat-sessioninsights.context_section")}
                    </span>
                    {context ? (
                      <span className="tabular-nums text-ink-3">
                        {t("context.tokens", { used: formatTokens(context.tokens), window: formatTokens(context.window) })}
                      </span>
                    ) : current > 0 ? (
                      <span className="font-medium tabular-nums text-ink-2">
                        {t("context.current_tokens", { tokens: formatTokens(current) })}
                      </span>
                    ) : null}
                  </div>
                  <span className="text-submeta text-ink-3" data-insights-context-scope>
                    {t("chat-sessioninsights.context_scope_hint")}
                  </span>
                </div>
                {showStackedBar && normalizedBreakdown ? (
                  <StackedBreakdownBar breakdown={normalizedBreakdown} current={barCurrent} onSelect={openCategory} />
                ) : context ? (
                  <ContextUsageBar usage={context} className="h-1.5 w-full" />
                ) : null}
                {context && (
                  <div className="flex flex-col gap-1">
                    <div className={cx("font-medium tabular-nums", TIER_TEXT[contextTier(context)])}>
                      {contextTooltip(context)}
                    </div>
                    <p className="leading-relaxed text-ink-3">{contextHint(context)}</p>
                  </div>
                )}
                {normalizedBreakdown && (
                  <BreakdownList
                    breakdown={normalizedBreakdown}
                    onSelect={openCategory}
                    unattributedTokens={showStackedBar ? unattributedTokens : 0}
                    compactSupported={compact.supported}
                    compactDisabled={compactDisabled}
                    assistant={isAssistant}
                  />
                )}
              </section>
            )
          )}

          {compactWindowControl}
          {hitText && <div className="flex items-center justify-between tabular-nums" data-insights-cache-hit>
            <span className="text-ink-3">{t("chat-sessioninsights.cache_hit_rate")}</span>
            <span className="font-medium text-ink">{hitText}</span>
          </div>}
          {tokens && (
            <DisclosureSection className={cx(hasContextSection && "border-t border-line pt-3")} data-insights-tokens headerClassName={FOLD_HEADER} bodyClassName="space-y-2 pt-2"
              header={
                <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="min-w-0">
                    {t("chat-sessioninsights.tokens_section")}{" "}
                    <span className="tabular-nums text-ink-3">
                      {t("chat-sessioninsights.total_tokens", { tokens: formatTokens(tokens.total) })}
                    </span>
                  </span>
                  <span className="text-submeta font-normal text-ink-3" data-insights-tokens-scope>
                    {t(hasUnloadedHistory ? "chat-sessioninsights.tokens_scope_hint_partial" : "chat-sessioninsights.tokens_scope_hint")}
                  </span>
                </span>
              }>
              <dl className={cx("grid tabular-nums", tokenFourCol ? "grid-cols-4 gap-1.5" : "grid-cols-2 gap-2")}>
                <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                  <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.input")}</dt>
                  <dd className="font-medium text-ink" data-insights-input>{formatTokens(tokens.input)}</dd>
                </div>
                <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                  <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.output")}</dt>
                  <dd className="font-medium text-ink" data-insights-output>{formatTokens(tokens.output)}</dd>
                </div>
                {tokens.hasCache && (
                  <>
                    <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                      <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.cache_read")}</dt>
                      <dd className="font-medium text-ink" data-insights-cache-read>{formatTokens(tokens.cacheRead)}</dd>
                    </div>
                    <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                      <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.cache_write")}</dt>
                      <dd className="font-medium text-ink" data-insights-cache-write>{formatTokens(tokens.cacheWrite)}</dd>
                    </div>
                  </>
                )}
              </dl>
              {tokens.models.length > 1 ? (
                <div className="flex flex-col gap-1.5" data-insights-models>
                  <div className="text-ink-3">{t("chat-sessioninsights.by_model")}</div>
                  <ul className="flex flex-col gap-1 tabular-nums">
                    {tokens.models.map((m) => {
                      const modelHit = formatHitRate(m.cacheHitRate);
                      const name = m.label || t("chat-sessioninsights.unknown_model");
                      const label = m.fast ? `${name} · ${t("chat-sessiondialogs.speed_fast")}` : name;
                      return (
                        <li key={`${m.model || "__unknown__"}\n${m.fast ? 1 : 0}`} className="flex items-center justify-between gap-2 rounded-lg bg-inset px-2.5 py-1.5">
                          <span className="min-w-0 truncate font-medium text-ink">{label}</span>
                          <span className="shrink-0 text-ink-3">
                            {formatTokens(m.total)}
                            {modelHit ? ` · ${modelHit}` : ""}
                          </span>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              ) : tokens.models.length === 1 && (tokens.models[0].label || tokens.models[0].fast) ? (
                <div className="flex items-center justify-between gap-2 text-ink-3" data-insights-model-single>
                  <span>{t("chat-sessioninsights.model_single")}</span>
                  <span className="truncate font-medium text-ink">
                    {tokens.models[0].fast
                      ? `${tokens.models[0].label || t("chat-sessioninsights.unknown_model")} · ${t("chat-sessiondialogs.speed_fast")}`
                      : tokens.models[0].label}
                  </span>
                </div>
              ) : null}
            </DisclosureSection>
          )}

          {performance && perfCount > 0 && (
            <DisclosureSection className={cx((hasContextSection || tokens) && "border-t border-line pt-3")} data-insights-performance headerClassName={FOLD_HEADER} bodyClassName="space-y-2 pt-2"
              header={t("chat-sessioninsights.performance_section")}>
              <dl
                className={perfGridClass}
                style={perfFiveSplit ? { gridTemplateColumns: "repeat(6, minmax(0, 1fr))" } : undefined}
              >
                {perfItems.map((item, idx) => {
                  const spanFullInTwoCol =
                    !perfFiveSplit &&
                    perfCount % 2 === 1 &&
                    perfCount > 1 &&
                    !(perfCount === 3 && !narrow && !turnRates) &&
                    (turnRates && perfCount === 3 ? idx === 0 : idx === perfCount - 1);
                  const fiveColStyle: CSSProperties | undefined = perfFiveSplit
                    ? { gridColumn: idx < 2 ? "span 3 / span 3" : "span 2 / span 2" }
                    : undefined;
                  return (
                    <div
                      key={item.key}
                      className={cx("min-w-0 rounded-lg bg-inset px-2.5 py-1.5", spanFullInTwoCol && "col-span-2")}
                      style={fiveColStyle}
                    >
                      <dt className="truncate text-ink-3">{item.label}</dt>
                      <dd className="font-medium text-ink" {...item.dataAttr}>{item.value}</dd>
                    </div>
                  );
                })}
              </dl>
              {turnRates && <p className="text-ink-3">{t("chat-sessioninsights.turn_rate_hint")}</p>}
            </DisclosureSection>
          )}
        </div>
      )}
    </div>,
    document.body,
  );
}
