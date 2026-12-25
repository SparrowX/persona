// Pure presentation helpers for Direction OKR custom read-only views (#41219).
// Handles same-snapshot pagination math, snapshot/layout drift detection, and visibility-bounded
// refresh limits without ever recomputing business completion rates on the client.
import type { OkrPresentationView } from "../api";

/** Visibility-aware bounded refresh cadence (ms) while the custom presentation panel is expanded. */
export const OKR_PRESENTATION_REFRESH_INTERVAL_MS = 60_000;

/** Maximum automatic background refreshes per expanded session before requiring manual refresh. */
export const OKR_PRESENTATION_MAX_AUTO_REFRESHES = 5;

export interface OkrPresentationAnchor {
  observationId: string;
  factDigest: string;
  layoutRevision: number;
  contractFingerprint: string;
}

export interface OkrPresentationPageRange {
  page: number;
  pageSize: number;
  totalRows: number;
  totalPages: number;
  startRow: number;
  endRow: number;
  /** True when the current page covers every row in the pinned snapshot (no hidden pages). */
  isCompleteScope: boolean;
  hasPrev: boolean;
  hasNext: boolean;
}

export type OkrPresentationDriftKind = "snapshot_changed" | "layout_changed" | null;

/** Extracts the immutable snapshot and layout anchor from an active presentation page. */
export function extractPresentationAnchor(
  pv: OkrPresentationView | null | undefined,
): OkrPresentationAnchor | null {
  if (!pv || pv.status !== "active") return null;
  if (!pv.observation_id && !pv.fact_digest && !pv.layout_revision && !pv.contract_fingerprint) {
    return null;
  }
  return {
    observationId: pv.observation_id ?? "",
    factDigest: pv.fact_digest ?? "",
    layoutRevision: pv.layout_revision ?? 0,
    contractFingerprint: pv.contract_fingerprint ?? "",
  };
}

/**
 * Checks whether a paged response drifted away from the pinned snapshot or layout version.
 * Returning a non-null drift kind tells the UI to surface a one-click reload of the latest
 * snapshot rather than silently mixing pages across different batches or layouts.
 */
export function detectPresentationDrift(
  anchor: OkrPresentationAnchor | null,
  incoming: OkrPresentationView | null | undefined,
): OkrPresentationDriftKind {
  if (!anchor || !incoming) return null;
  if (incoming.status === "contract_changed") return "layout_changed";
  if (incoming.status === "coherence_conflict") return "snapshot_changed";
  if (incoming.status !== "active") return null;

  if (
    (anchor.layoutRevision > 0 &&
      incoming.layout_revision !== undefined &&
      incoming.layout_revision !== anchor.layoutRevision) ||
    (anchor.contractFingerprint &&
      incoming.contract_fingerprint &&
      incoming.contract_fingerprint !== anchor.contractFingerprint)
  ) {
    return "layout_changed";
  }

  if (
    (anchor.observationId &&
      incoming.observation_id &&
      incoming.observation_id !== anchor.observationId) ||
    (anchor.factDigest &&
      incoming.fact_digest &&
      incoming.fact_digest !== anchor.factDigest)
  ) {
    return "snapshot_changed";
  }

  return null;
}

/** Computes 1-indexed row bounds, page counts, and complete-scope flag for a presentation page. */
export function computePresentationPageRange(
  pv: Pick<OkrPresentationView, "page" | "page_size" | "total_rows" | "has_more">,
): OkrPresentationPageRange {
  const page = Math.max(1, pv.page ?? 1);
  const pageSize = Math.max(1, pv.page_size ?? 1);
  const totalRows = Math.max(0, pv.total_rows ?? 0);
  const totalPages = totalRows > 0 ? Math.max(1, Math.ceil(totalRows / pageSize)) : 1;
  const startRow = totalRows > 0 ? Math.min(totalRows, (page - 1) * pageSize + 1) : 0;
  const endRow = totalRows > 0 ? Math.min(totalRows, startRow + pageSize - 1) : 0;
  const hasPrev = page > 1;
  const hasNext = Boolean(pv.has_more) || (totalRows > 0 && endRow < totalRows);
  const isCompleteScope = totalRows > 0 && startRow === 1 && endRow === totalRows && !hasNext;
  return {
    page,
    pageSize,
    totalRows,
    totalPages,
    startRow,
    endRow,
    isCompleteScope,
    hasPrev,
    hasNext,
  };
}

/** Reads the plain-text fallback from a raw ContextView object when present. */
export function extractContextViewFallback(raw: unknown): string | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const fb = (raw as Record<string, unknown>).fallback;
  return typeof fb === "string" && fb.trim() ? fb : null;
}
