/** The subset of GET /api/v1/kb/stats used by the Overview's knowledge summary. */
export type KBStats = {
  entries: { total: number };
  /** False until the hub's first background count scan completes. Older hubs omit it. */
  counts_ready?: boolean;
  /** True while the first count is unavailable. Older hubs omit it. */
  counts_pending?: boolean;
  disk?: { bytes: number };
  search_index?: { ready: boolean; updated_at?: string };
};

/**
 * A zero in `entries.total` means "not counted yet" only when the hub says the first scan is not ready. Hubs from
 * before asynchronous counts omit both fields and computed entries synchronously, so their zero is a real zero.
 */
export function kbCountsPending(stats: Pick<KBStats, "counts_ready" | "counts_pending">): boolean {
  if (stats.counts_ready === true) return false;
  return stats.counts_ready === false || stats.counts_pending === true;
}

/** Pending-count polling backoff: 3s, 6s, 12s, then a 30s ceiling. */
export function kbPendingRetryDelay(attempt: number): number {
  const delays = [3000, 6000, 12000, 30000] as const;
  return delays[Math.min(Math.max(attempt, 0), delays.length - 1)]!;
}

/** The count part of the summary: an explicit counting state until ready, then the numeric total (including 0). */
export function kbCountLabel(
  stats: Pick<KBStats, "entries" | "counts_ready" | "counts_pending">,
  counting: string,
  total: (count: number) => string,
): string {
  return kbCountsPending(stats) ? counting : total(stats.entries.total);
}
