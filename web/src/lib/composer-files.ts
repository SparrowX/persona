// A composer's files (#8361, docs/protocol/protocol.md "Sending files"; iOS FileAttachments): each picked file is uploaded
// to the conversation's machine, `TOGETHER` at a time, and waits as a tile above the input until the message goes with
// it as a `<persona-file kind="file">` tag after what was typed. Nothing goes into the text. Kept per draft key outside
// the composer, so an upload goes on when the box shows another conversation or closes, and a failed one stays to try
// again or remove.
import { ApiError, errorText } from "./api";
import { conversationKeyDeleted } from "./conversation-deleted";
import { getComposerFiles, MAX_FILES, uploadState } from "./composer-file-drafts";
import { getState } from "./store";
import { t } from "../i18n";
import { toast } from "../ui/atoms";

export {
  fileXML, filesBusy, getComposerFiles, isComposerFileBusy, MAX_FILES, readyFiles, removeFile, restoreFiles, splitFileTags,
  takeReadyFiles, useComposerFiles, withFiles, type ComposerFile,
} from "./composer-file-drafts";

const { jobs, currentOwner, mounted, nextId, set, update, isFailed, hasCompressing, waitingKeys } = uploadState;

const VIDEO_EXTS = new Set(["mp4", "m4v", "mov", "webm", "mkv", "ogv", "avi", "3gp", "ts", "mts", "m2ts"]);

function isVideoAttachment(file: Pick<File, "name" | "type">): boolean {
  const mime = (file.type || "").split(";", 1)[0].trim().toLowerCase();
  if (mime.startsWith("video/")) return true;
  if (mime && mime !== "application/octet-stream") return false;
  const base = file.name.split(/[\\/]/).pop()?.toLowerCase() ?? "";
  const dot = base.lastIndexOf(".");
  return dot > 0 && VIDEO_EXTS.has(base.slice(dot + 1));
}

/** How many upload at once; the others wait their turn. */
export const TOGETHER = 3;
/** What the hub takes in one chat upload (proto.MaxUploadBytes). */
export const MAX_FILE_BYTES = 200 * 1024 * 1024;
/** Failed uploads stay retryable in their draft, but unmounted ones must not retain arbitrary File objects forever. */
const MAX_FAILED_JOBS = 40;
const MAX_FAILED_JOB_BYTES = 256 * 1024 * 1024;

/** Where a file goes: the composer's own destination (a health conversation's reports), else kept with the chat's
 *  pictures where the hub knows how or may (its features not in yet: an older hub refuses it and the file goes again
 *  without), else the temp directory as before. */
export function fileDestination(own: string | undefined, features: readonly string[]): string | undefined {
  return own ?? (!features.length || features.includes("upload_attachment") ? "attachment" : undefined);
}

/** Files picked for the composer `key` of a conversation on machine `mid`. Oversized videos are admitted and
 *  compressed locally before upload; oversized non-video files are refused in `tooBig`. */
export function addFiles(key: string, mid: string, picked: File[], dest?: string): { tooMany: number; tooBig: string[] } {
  if (conversationKeyDeleted(key)) return { tooMany: 0, tooBig: [] };
  const room = Math.max(0, MAX_FILES - getComposerFiles(key).length);
  const candidates = picked.slice(0, room);
  const tooBig = candidates.filter((f) => f.size > MAX_FILE_BYTES && !isVideoAttachment(f)).map((f) => f.name);
  const taken = candidates.filter((f) => f.size <= MAX_FILE_BYTES || isVideoAttachment(f));
  const where = fileDestination(dest, getState().features);
  const added = taken.map((blob) => {
    const id = nextId();
    jobs.set(id, { key, mid, blob, dest: where, owner: currentOwner(), pump: pumpAll });
    return { id, name: blob.name, size: blob.size, sent: 0, state: "waiting" as const };
  });
  if (added.length) set(key, [...getComposerFiles(key), ...added]);
  pumpAll(key);
  return { tooMany: Math.max(0, picked.length - room), tooBig };
}

/** Releases the oldest failed upload Blobs from unmounted drafts while leaving the error tile and its name in place. */
export function trimFailedFileJobs(maxJobs = MAX_FAILED_JOBS, maxBytes = MAX_FAILED_JOB_BYTES): string[] {
  const evicted: string[] = [];
  for (;;) {
    const retained = [...jobs.entries()]
      .filter(([id, job]) => (job.prepared || job.blob) && isFailed(job.key, id))
      .map(([id, job]) => ({ id, job }));
    const bytes = retained.reduce((sum, { job }) => sum + (job.prepared?.size ?? job.blob?.size ?? 0), 0);
    if (retained.length <= maxJobs && bytes <= maxBytes) break;
    const victim = retained.find(({ job }) => !mounted.has(job.key));
    if (!victim) break;
    const cleanup = victim.job.cleanup;
    victim.job.cleanup = undefined;
    victim.job.prepared = undefined;
    victim.job.blob = undefined;
    void cleanup?.();
    update(victim.job.key, victim.id, { needsFile: true, error: undefined });
    evicted.push(victim.id);
  }
  return evicted;
}

/** A failed one goes again. False means its Blob was released and the caller should open the file picker instead. */
export function retryFile(key: string, id: string): boolean {
  const file = getComposerFiles(key).find((f) => f.id === id && f.state === "failed");
  const job = jobs.get(id);
  if (!file || (!job?.prepared && !job?.blob) || file.needsFile) {
    if (file && job && !job.prepared && !job.blob) update(key, id, { needsFile: true, error: undefined });
    return false;
  }
  update(key, id, { state: "waiting", sent: 0, progress: undefined, error: undefined, needsFile: undefined });
  pumpAll(key);
  return true;
}

/** The upload code, loaded on first use (it stays out of the first screen) and once for every upload. */
let loaded: Promise<typeof import("./file-ops")> | undefined;
const uploadCode = () =>
  (loaded ??= import("./file-ops").catch((e) => {
    loaded = undefined; // a chunk that did not load is asked for again next time
    throw e;
  }));

/** Browser-native video compression, loaded only when an oversized video actually needs it. */
let videoCompressLoaded: Promise<typeof import("./video-compress")> | undefined;
const videoCompressCode = () =>
  (videoCompressLoaded ??= import("./video-compress").catch((e) => {
    videoCompressLoaded = undefined;
    throw e;
  }));

function needsLocalCompression(job: { blob?: File; prepared?: File }): boolean {
  return Boolean(!job.prepared && job.blob && job.blob.size > MAX_FILE_BYTES && isVideoAttachment(job.blob));
}

function compressionErrorMessage(code: string, name: string): string {
  switch (code) {
    case "unsupported_browser":
      return t("chat-composeroverlays.video_compress_unsupported_browser");
    case "unsupported_format":
      return t("chat-composeroverlays.video_compress_unsupported_format", { name });
    case "audio_unsupported":
      return t("chat-composeroverlays.video_compress_audio_unsupported", { name });
    case "too_long":
      return t("chat-composeroverlays.video_compress_too_long", { name });
    case "too_large":
      return t("chat-composeroverlays.video_compress_too_large", { name });
    default:
      return t("chat-composeroverlays.video_compress_failed", { name });
  }
}

/** Starts waiting files of `key` and, when the single compression slot frees up, any other draft waiting to compress. */
function pumpAll(primaryKey: string) {
  pump(primaryKey);
  if (!hasCompressing()) {
    for (const otherKey of waitingKeys()) {
      if (otherKey !== primaryKey) pump(otherKey);
    }
  }
}

/** Starts the next waiting ones of `key` while fewer than `TOGETHER` are active; at most one video compresses at a time. */
function pump(key: string) {
  let running = getComposerFiles(key).filter((f) => f.state === "uploading" || f.state === "compressing").length;
  for (const f of getComposerFiles(key)) {
    if (running >= TOGETHER) break;
    if (f.state !== "waiting") continue;
    const job = jobs.get(f.id);
    if (!job) continue;
    const compress = needsLocalCompression(job);
    if (compress && hasCompressing()) continue;
    running++;
    update(key, f.id, compress ? { state: "compressing", progress: 0 } : { state: "uploading", progress: undefined });
    void run(f.id);
  }
}

async function run(id: string) {
  const job = jobs.get(id);
  if (!job) return;
  const original = job.blob;
  if (!job.prepared && !original) {
    update(job.key, id, { state: "failed", needsFile: true, error: undefined });
    return;
  }
  const ctl = new AbortController();
  job.ctl = ctl;
  const stillLive = () => jobs.get(id) === job && job.owner === currentOwner() && !conversationKeyDeleted(job.key) && !ctl.signal.aborted;
  const progress = (sent: number) => {
    if (jobs.get(id) === job) update(job.key, id, { sent });
  };
  let compressionFailed = false;
  try {
    let uploadBlob = job.prepared ?? original!;
    if (!job.prepared && uploadBlob.size > MAX_FILE_BYTES && isVideoAttachment(uploadBlob)) {
      const { compressVideoFile } = await videoCompressCode();
      if (!stillLive()) return;
      let result;
      try {
        result = await compressVideoFile(uploadBlob, {
          maxBytes: MAX_FILE_BYTES,
          signal: ctl.signal,
          onProgress: (ratio) => {
            if (stillLive()) update(job.key, id, { state: "compressing", progress: ratio });
          },
        });
      } catch (e) {
        compressionFailed = true;
        throw e;
      }
      if (!stillLive()) {
        await result.cleanup().catch(() => {});
        return;
      }
      if (result.file.size > MAX_FILE_BYTES) {
        await result.cleanup().catch(() => {});
        compressionFailed = true;
        const { VideoCompressError } = await videoCompressCode();
        throw new VideoCompressError("too_large");
      }
      job.prepared = result.file;
      job.duration = result.duration;
      job.cleanup = result.cleanup;
      uploadBlob = result.file;
      update(job.key, id, { state: "uploading", name: uploadBlob.name, size: uploadBlob.size, sent: 0, progress: undefined });
      // Compression slot is now free: let any other queued oversized video start compressing while this one uploads.
      pumpAll(job.key);
    }

    const { uploadAttachment } = await uploadCode();
    if (!stillLive()) return;
    let out;
    try {
      out = await uploadAttachment(job.mid, uploadBlob, { dest: job.dest, signal: ctl.signal, onProgress: progress });
    } catch (e) {
      // an older hub refused the destination: the temp directory, as before
      if (job.dest !== "attachment" || !(e instanceof ApiError) || e.status !== 400 || !/unknown dest/.test(e.message)) throw e;
      job.dest = undefined;
      out = await uploadAttachment(job.mid, uploadBlob, { signal: ctl.signal, onProgress: progress });
    }
    if (!stillLive()) return;
    const size = out.size || uploadBlob.size;
    const cleanup = job.cleanup;
    job.cleanup = undefined;
    job.prepared = undefined;
    jobs.delete(id); // on the machine: the picked file and any temporary compressed copy are no longer needed
    void cleanup?.();
    const kind = isVideoAttachment(uploadBlob) ? "video" : "file";
    update(job.key, id, {
      state: "ready",
      sent: size,
      size,
      progress: undefined,
      file: { kind, path: out.path, name: uploadBlob.name, size, ...(job.duration !== undefined ? { duration: job.duration } : {}) },
    });
  } catch (e) {
    if (jobs.get(id) !== job || ctl.signal.aborted) return;
    const isCompressErr = e instanceof Error && e.name === "VideoCompressError" && "code" in e && typeof (e as { code?: unknown }).code === "string";
    if (isCompressErr) {
      const error = compressionErrorMessage((e as { code: string }).code, original?.name ?? "");
      update(job.key, id, { state: "failed", sent: 0, progress: undefined, error });
      toast(error, "error");
    } else if (compressionFailed) {
      const error = compressionErrorMessage("failed", original?.name ?? "");
      update(job.key, id, { state: "failed", sent: 0, progress: undefined, error });
      toast(error, "error");
    } else {
      const error = e instanceof ApiError && e.code === "too_large" ? t("chat-composer.file_too_large") : errorText(e);
      update(job.key, id, { state: "failed", sent: 0, progress: undefined, error });
      toast(t("chat-composer.upload_failed", { error }), "error");
    }
  } finally {
    job.ctl = undefined;
    pumpAll(job.key);
    trimFailedFileJobs();
  }
}
