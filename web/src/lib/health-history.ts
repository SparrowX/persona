// Permanent host-owned Health read-only history & export client (#38977, #41609).
// Consumes the six Manager-owned history routes directly so stored intake, strength and raw archive
// sample records remain browsable and exportable even when the Health extension is disabled,
// uninstalled, or omitted from a core-only build.
//
// Manager isolation follows lib/manager-choice.ts: every route includes `space=health` so the
// sidebar's chosen assistant never overrides the Health space's default manager, while an explicit
// `manager` option routes to that manager via `itemHeaders`.
import { api, apiBlob } from "./api";
import { itemHeaders } from "./manager-choice";
import { downloadHubFile } from "./url-sign";

export const HEALTH_HISTORY_DATASETS = ["intake", "strength", "samples"] as const;
export type HealthHistoryDataset = (typeof HEALTH_HISTORY_DATASETS)[number];

/** Maximum page size accepted by server/internal/healthhost/history/history.go. */
export const MAX_HEALTH_HISTORY_LIMIT = 1000;
/** Default UI page size for incremental browsing. */
export const DEFAULT_HEALTH_HISTORY_LIMIT = 50;

/** Mirrors assistantwire.HealthIntakeRow. */
export interface HealthIntakeHistoryRow {
  id: string;
  kind: string;
  amount: number;
  at: string;
  note: string;
  seq: number;
  created_at: string;
  deleted_at?: string;
}

/** Mirrors assistantwire.HealthStrengthHistoryRow (StrengthSet + joined exercise/workout fields). */
export interface HealthStrengthHistoryRow {
  id: string;
  exercise: string;
  exercise_name: string;
  weight: number;
  reps: number;
  warmup: boolean;
  at: string;
  workout_id?: string;
  draft_id?: string;
  workout_start?: string;
  workout_end?: string;
  seq: number;
  created_at: string;
  deleted_at?: string;
}

/** Mirrors assistantwire.HealthArchiveAssociation. */
export interface HealthArchiveAssociationRow {
  uuid: string;
  type: string;
}

/** Mirrors assistantwire.HealthArchiveSample. */
export interface HealthArchiveSampleHistoryRow {
  seq: number;
  op: "upsert" | "delete" | (string & {});
  uuid: string;
  revision: number;
  type: string;
  kind?: string;
  start?: string;
  end?: string;
  tz?: string;
  tz_source?: string;
  value: number | null;
  value_label?: string;
  unit: string;
  source_bundle_id: string;
  source_name: string;
  source_version: string;
  device?: unknown;
  metadata?: unknown;
  extra?: unknown;
  associations?: HealthArchiveAssociationRow[];
  stream?: string;
  generation: number;
  received_at?: string;
  deleted_at?: string;
  reason?: string;
}

export interface HealthHistoryRowMap {
  intake: HealthIntakeHistoryRow;
  strength: HealthStrengthHistoryRow;
  samples: HealthArchiveSampleHistoryRow;
}

/** Mirrors server/internal/healthhost/history/history.go pageBody[T]. */
export interface HealthHistoryPage<T> {
  changes: T[];
  next: string;
  has_more: boolean;
  high_water?: string;
}

export interface HealthHistoryQuery {
  /** Exclusive sequence cursor (`after >= 0`). */
  after?: string | number;
  /** Maximum rows per page (`1..1000`). */
  limit?: number;
  /** Sample type filter for the `samples` dataset only (empty values omitted). */
  types?: readonly string[];
  /** Optional explicit manager override; omitted targets the default manager. */
  manager?: string;
  signal?: AbortSignal;
  dedupe?: boolean;
}

function normalizeCursor(after: string | number | undefined): string | undefined {
  if (after === undefined || after === null || after === "") return undefined;
  const raw = typeof after === "number" ? (Number.isSafeInteger(after) && after >= 0 ? String(after) : undefined) : after.trim();
  if (!raw || !/^\d+$/.test(raw)) return undefined;
  return raw;
}

function normalizeLimit(limit: number | undefined): string | undefined {
  if (limit === undefined || !Number.isFinite(limit)) return undefined;
  const n = Math.trunc(limit);
  if (n < 1) return "1";
  return String(Math.min(MAX_HEALTH_HISTORY_LIMIT, n));
}

function normalizeSampleTypes(types: readonly string[] | undefined): string | undefined {
  if (!types?.length) return undefined;
  const cleaned = types.map((t) => t.trim()).filter(Boolean);
  return cleaned.length ? cleaned.join(",") : undefined;
}

function buildHistoryPath(dataset: HealthHistoryDataset, exportRoute: boolean, query?: Pick<HealthHistoryQuery, "after" | "limit" | "types">): string {
  const params = new URLSearchParams();
  // `space=health` tells lib/manager-choice.ts `managerHeaderFor` never to attach the sidebar's
  // chosen assistant header, keeping Health history isolated to the default manager unless
  // explicitly overridden by `itemHeaders(query.manager)`.
  params.set("space", "health");
  const after = normalizeCursor(query?.after);
  if (after !== undefined && after !== "0") params.set("after", after);
  const limit = normalizeLimit(query?.limit);
  if (limit !== undefined) params.set("limit", limit);
  if (dataset === "samples") {
    const types = normalizeSampleTypes(query?.types);
    if (types) params.set("types", types);
  }
  const suffix = exportRoute ? "/export" : "";
  return `/assistant/health/history/${dataset}${suffix}?${params.toString()}`;
}

/** Builds the /api/v1-relative path for a paginated Health history dataset read. */
export function healthHistoryPath(dataset: HealthHistoryDataset, query?: Pick<HealthHistoryQuery, "after" | "limit" | "types">): string {
  return buildHistoryPath(dataset, false, query);
}

/** Builds the /api/v1-relative path for a Health history NDJSON export stream. */
export function healthHistoryExportPath(dataset: HealthHistoryDataset, query?: Pick<HealthHistoryQuery, "after" | "limit" | "types">): string {
  return buildHistoryPath(dataset, true, query);
}

function normalizePage<T>(raw: Partial<HealthHistoryPage<T>> | null | undefined, fallbackAfter?: string | number): HealthHistoryPage<T> {
  const changes = Array.isArray(raw?.changes) ? raw.changes : [];
  const next = typeof raw?.next === "string" && raw.next !== "" ? raw.next : (normalizeCursor(fallbackAfter) ?? "0");
  const out: HealthHistoryPage<T> = {
    changes,
    next,
    has_more: raw?.has_more === true,
  };
  if (typeof raw?.high_water === "string" && raw.high_water !== "") out.high_water = raw.high_water;
  return out;
}

/** Reads one page from a host-owned permanent Health history dataset. */
export function readHealthHistory<D extends HealthHistoryDataset>(
  dataset: D,
  query: HealthHistoryQuery = {},
): Promise<HealthHistoryPage<HealthHistoryRowMap[D]>> {
  const path = healthHistoryPath(dataset, query);
  return api<Partial<HealthHistoryPage<HealthHistoryRowMap[D]>>>(path, {
    headers: itemHeaders(query.manager),
    signal: query.signal,
    dedupe: query.dedupe,
  }).then((page) => normalizePage(page, query.after));
}

export function readHealthIntakeHistory(query: Omit<HealthHistoryQuery, "types"> = {}): Promise<HealthHistoryPage<HealthIntakeHistoryRow>> {
  return readHealthHistory("intake", query);
}

export function readHealthStrengthHistory(query: Omit<HealthHistoryQuery, "types"> = {}): Promise<HealthHistoryPage<HealthStrengthHistoryRow>> {
  return readHealthHistory("strength", query);
}

export function readHealthSamplesHistory(query: HealthHistoryQuery = {}): Promise<HealthHistoryPage<HealthArchiveSampleHistoryRow>> {
  return readHealthHistory("samples", query);
}

function parseDownloadFilename(contentDisposition: string | null, fallback: string): string {
  if (!contentDisposition) return fallback;
  const match = /filename="([^"]+)"/i.exec(contentDisposition) ?? /filename=([^\s;]+)/i.exec(contentDisposition);
  const raw = match?.[1]?.trim();
  if (!raw || raw.includes("/") || raw.includes("\\")) return fallback;
  return raw;
}

/** Streams a permanent Health history NDJSON export with credentials and Manager isolation headers. */
export async function exportHealthHistory(
  dataset: HealthHistoryDataset,
  query: HealthHistoryQuery = {},
): Promise<{ blob: Blob; filename: string }> {
  let filename = `health-${dataset}-history.ndjson`;
  const path = healthHistoryExportPath(dataset, query);
  const blob = await apiBlob(path, {
    headers: itemHeaders(query.manager),
    signal: query.signal,
    timeout: 0,
    onResponse: (headers) => {
      filename = parseDownloadFilename(headers.get("Content-Disposition"), filename);
    },
  });
  return { blob, filename };
}

/** Downloads a permanent Health history NDJSON export in the browser and returns the resolved filename. */
export async function downloadHealthHistoryExport(
  dataset: HealthHistoryDataset,
  query: HealthHistoryQuery = {},
): Promise<string> {
  const { blob, filename } = await exportHealthHistory(dataset, query);
  const url = URL.createObjectURL(blob);
  await downloadHubFile(url, filename);
  return filename;
}
