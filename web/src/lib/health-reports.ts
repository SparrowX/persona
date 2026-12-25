// Neutral host client for the Health space's stored checkup reports, Health memory, Health space
// conversations, Health track dispatch payload, and default-manager write fencing (#13430, #41609).
// Used by retained Space/read-only panels without importing web/src/modules/health/.
import { t } from "../i18n";
import { api, enc } from "./api";
import { MAX_FILE, quotePath, sendFile } from "./attachments";
import { confirmedDefaultManager, defaultManager, onDefaultManager } from "./manager-choice";
import type { MemoryFile } from "./memory";
import {
  HEALTH_TRACK,
  isExternalLauncher,
  resetSpaceConversationsBackoff,
  type Track,
  type TrackDispatchDefaults,
} from "./tracks";
import type { Session } from "./types";

/** One report in reports/ (GET /machines/{mid}/health/reports, docs/protocol/protocol.md): an original, its record, or both. */
export interface HealthReport {
  name: string;
  title: string;
  path?: string;
  record_path?: string;
  size: number;
  modified_at: string;
}

export const HEALTH_REPORT_ACCEPT = "application/pdf,image/*";
export const HEALTH_MEMORY_PATH = "/assistant/memory?space=health";

export const healthReportsPath = (mid: string) => `/machines/${enc(mid)}/health/reports`;
export const healthReportItemPath = (mid: string, name: string) => `${healthReportsPath(mid)}/${enc(name)}`;
export const healthMemoryItemPath = (name: string) => `/assistant/memory/${enc(name)}?space=health`;

/** Lists stored checkup reports on the Health space's machine (`mid`). */
export async function listHealthReports(mid: string, opts?: { signal?: AbortSignal; dedupe?: boolean }): Promise<HealthReport[]> {
  const r = await api<{ reports?: HealthReport[] }>(healthReportsPath(mid), { signal: opts?.signal, dedupe: opts?.dedupe });
  return Array.isArray(r?.reports) ? r.reports : [];
}

/** Reads a stored checkup report's Markdown summary file on machine `mid`. */
export async function readHealthReportRecord(mid: string, recordPath: string, opts?: { signal?: AbortSignal }): Promise<string> {
  const r = await api<{ text?: string }>(`/machines/${enc(mid)}/file?path=${enc(recordPath)}`, { signal: opts?.signal });
  return r?.text ?? "";
}

/** Deletes a stored checkup report (its original and summary) on machine `mid`. */
export async function deleteHealthReport(mid: string, name: string, opts?: { signal?: AbortSignal }): Promise<void> {
  await api(healthReportItemPath(mid, name), { method: "DELETE", signal: opts?.signal });
}

/** Uploads checkup report files sequentially to machine `mid` under the Health destination and returns
 *  the initial conversation prompt naming every uploaded file path. Rejects before uploading if any file
 *  exceeds MAX_FILE so partial batches are never started. */
export async function uploadHealthReports(
  mid: string,
  files: readonly File[],
  opts?: { signal?: AbortSignal; formatPrompt?: (quotedPaths: string) => string },
): Promise<string> {
  const big = files.find((f) => f.size > MAX_FILE);
  if (big) throw new Error(t("chat-composer.file_too_large"));
  const paths: string[] = [];
  for (const f of files) {
    paths.push(quotePath(await sendFile(mid, f, { dest: "health", signal: opts?.signal })));
  }
  const joined = paths.join(" ");
  return opts?.formatPrompt ? opts.formatPrompt(joined) : t("spaces.health_report_prompt", { paths: joined });
}

/** Starts a conversation in the Health space, always targeting the default manager (`?space=health`). */
export function startHealthSpaceConversation(body: Record<string, unknown>): Promise<{ session: Session }> {
  resetSpaceConversationsBackoff(HEALTH_TRACK);
  return api<{ session: Session }>(`/assistant/conversations?space=${HEALTH_TRACK}`, {
    method: "POST",
    json: { ...body, space: HEALTH_TRACK },
  });
}

/** Lists Health space memory files from the default manager (`?space=health`). */
export async function listHealthMemory(opts?: { signal?: AbortSignal; dedupe?: boolean }): Promise<MemoryFile[]> {
  const r = await api<{ files?: MemoryFile[] }>(HEALTH_MEMORY_PATH, { signal: opts?.signal, dedupe: opts?.dedupe });
  return Array.isArray(r?.files) ? r.files : [];
}

/** Deletes one Health space memory file from the default manager (`?space=health`). */
export async function deleteHealthMemory(name: string, opts?: { signal?: AbortSignal }): Promise<void> {
  await api(healthMemoryItemPath(name), { method: "DELETE", signal: opts?.signal });
}

/** Draft form fields for the Health space's default conversation execution dispatch. */
export interface HealthDispatchDraft {
  launcher: string;
  runtime: string;
  channel: string;
  model: string;
  effort: string;
}

/** Builds the strict conversation-execution dispatch subset accepted by PUT /api/v1/assistant/tracks/health.
 *  When `launcher` is set, legacy `runtime` and `channel` fields are omitted; returns null when empty. */
export function buildHealthDispatchPayload(draft: HealthDispatchDraft): TrackDispatchDefaults | null {
  const launcher = draft.launcher.trim();
  const runtime = launcher ? "" : draft.runtime.trim();
  const channel = launcher ? "" : draft.channel.trim();
  const model = draft.model.trim();
  const effort = draft.effort.trim();
  const out: TrackDispatchDefaults = {};
  if (launcher) out.launcher = launcher;
  if (runtime) out.runtime = runtime;
  if (channel) out.channel = channel;
  if (model) out.model = model;
  if (effort) out.effort = effort;
  return Object.keys(out).length ? out : null;
}

/** Persists or resets the Health space's default dispatch configuration on the default manager. */
export function saveHealthTrackDispatch(revision: number, dispatch: TrackDispatchDefaults | null): Promise<Track> {
  if (dispatch?.launcher && isExternalLauncher(dispatch.launcher)) {
    throw new Error("external launcher is disallowed in health dispatch");
  }
  return api<Track>(`/assistant/tracks/${enc(HEALTH_TRACK)}`, {
    method: "PUT",
    json: { revision, config_override: { dispatch } },
    skipManagerSelection: true,
  });
}

/** Thrown when a queued Health host write is aborted before dispatch because the settled default manager
 *  or bound target scope changed while an earlier write was still in flight. */
export class StaleHealthScopeError extends Error {
  constructor(reason = "health scope changed") {
    super(reason);
    this.name = "StaleHealthScopeError";
  }
}

export interface HealthWriteResult<T> {
  value: T;
  /** False when the scope changed while the request was already in flight, so callers must discard UI side effects. */
  current: boolean;
}

/** Serializes Health host writes with settled default-manager and scope fencing:
 *  - writes execute strictly in submission order;
 *  - a settled default-manager switch (or explicit `invalidate()`) immediately advances the scope and
 *    detaches the queue so pending queued writes abort before dispatch with `StaleHealthScopeError`;
 *  - already in-flight writes settle with `current: false` so late responses never overwrite the new scope. */
export class HealthScopeWriteQueue {
  private scope = 0;
  private queue: Promise<unknown> = Promise.resolve();
  private readonly unsub: () => void;

  constructor() {
    this.unsub = onDefaultManager((was) => {
      if (!was.settled) return;
      this.invalidate();
    });
  }

  /** Current scope generation, incremented on settled default-manager switches or explicit resets (e.g. `mid` change). */
  generation(): number {
    return this.scope;
  }

  /** Advances the scope generation and resets the queue so queued writes abort before dispatch. */
  invalidate(): void {
    this.scope++;
    this.queue = Promise.resolve();
  }

  /** Enqueues a write bound to the current scope and confirmed default manager. */
  enqueue<T>(send: () => Promise<T>): Promise<HealthWriteResult<T>> {
    const myScope = this.scope;
    const myDefault = confirmedDefaultManager();
    const isStale = () => this.scope !== myScope || (myDefault !== undefined && defaultManager() !== myDefault);

    const run = this.queue.then(() => {
      if (isStale()) throw new StaleHealthScopeError();
      return send();
    });
    this.queue = run.catch(() => undefined);
    return run.then((value) => ({ value, current: !isStale() }));
  }

  dispose(): void {
    this.invalidate();
    this.unsub();
  }
}
