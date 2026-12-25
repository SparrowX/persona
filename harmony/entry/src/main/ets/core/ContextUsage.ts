export const CONTEXT_WARN_USED: number = 80;
export const CONTEXT_DANGER_USED: number = 90;

export type ContextUsageTier = 'ok' | 'warn' | 'danger';

export interface UnifiedContextUsage {
  readonly tokens: number;
  readonly window: number;
  readonly usedPercent: number;
  readonly leftPercent: number;
  readonly tier: ContextUsageTier;
  readonly cacheHitPercent: number | null;
}

function asObj(raw: Object | null | undefined): Record<string, Object> | null {
  if (raw === undefined || raw === null || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function positiveInt(raw: Object | undefined): number {
  return typeof raw === 'number' && Number.isFinite(raw) && raw > 0 ? Math.trunc(raw) : 0;
}

export function contextTierForPercent(usedPercent: number): ContextUsageTier {
  if (usedPercent >= CONTEXT_DANGER_USED) return 'danger';
  if (usedPercent >= CONTEXT_WARN_USED) return 'warn';
  return 'ok';
}

function extractCacheHitPercent(
  primary: Record<string, Object> | null,
  fallback: Record<string, Object> | null,
): number | null {
  const sources: Record<string, Object>[] = [];
  if (primary) sources.push(primary);
  if (fallback) sources.push(fallback);

  for (const src of sources) {
    const usageObj = asObj(src['usage']);
    const cacheRead = positiveInt(usageObj?.['cache_read']);
    const cacheWrite = positiveInt(usageObj?.['cache_write']);
    const inputTokens = positiveInt(usageObj?.['in']);
    const denom = inputTokens + cacheWrite + cacheRead;
    if (denom > 0 && cacheRead > 0) {
      return Math.min(100, Math.max(0, Math.round((cacheRead / denom) * 100)));
    }
  }

  return null;
}

/**
 * Merges session snapshot (`session.context_tokens` / `session.context_window`) with optional
 * `/sessions/{mid}/{sid}/info` payload, respecting `usage_unknown`.
 */
export function computeContextUsage(
  sessionData: Object | null | undefined,
  infoData?: Object | null | undefined,
): UnifiedContextUsage | null {
  const session = asObj(sessionData);
  const info = asObj(infoData);
  if (info?.['usage_unknown'] === true || session?.['usage_unknown'] === true) {
    return null;
  }

  const tokens = positiveInt(info?.['context_tokens']) || positiveInt(session?.['context_tokens']);
  const window = positiveInt(info?.['context_window']) || positiveInt(session?.['context_window']);
  if (tokens <= 0 || window <= 0) {
    return null;
  }

  const usedPercent = Math.min(100, Math.max(0, Math.round((tokens / window) * 100)));
  const leftPercent = Math.max(0, 100 - usedPercent);
  const tier = contextTierForPercent(usedPercent);
  const cacheHitPercent = extractCacheHitPercent(info, session);

  return {
    tokens,
    window,
    usedPercent,
    leftPercent,
    tier,
    cacheHitPercent,
  };
}
