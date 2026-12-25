// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import {
  compressedVideoName,
  compressVideoFile,
  DEFAULT_VIDEO_LIMIT_BYTES,
  isVideoFile,
  planVideoCompression,
  probeContainerAudio,
  selectRecorderFormat,
  VideoCompressError,
} from "./video-compress";

function fourCC(tag: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(tag, (c) => c.charCodeAt(0));
}

function box(type: string, body: Uint8Array<ArrayBuffer>): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(new ArrayBuffer(8 + body.length));
  const view = new DataView(out.buffer);
  view.setUint32(0, out.length);
  out.set(fourCC(type), 4);
  out.set(body, 8);
  return out;
}

function concat(...parts: Uint8Array<ArrayBuffer>[]): Uint8Array<ArrayBuffer> {
  const total = parts.reduce((sum, p) => sum + p.length, 0);
  const out = new Uint8Array(new ArrayBuffer(total));
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

function hdlrBox(handler: "vide" | "soun"): Uint8Array<ArrayBuffer> {
  const body = new Uint8Array(new ArrayBuffer(12));
  body.set(fourCC(handler), 8);
  return box("hdlr", body);
}

function makeSyntheticMp4(handlers: ("vide" | "soun")[]): Blob {
  const ftyp = box("ftyp", concat(fourCC("isom"), new Uint8Array(new ArrayBuffer(4))));
  const mdat = box("mdat", new Uint8Array(new ArrayBuffer(64)));
  const traks = handlers.map((h) => box("trak", box("mdia", hdlrBox(h))));
  const moov = box("moov", concat(...traks));
  return new Blob([ftyp, mdat, moov], { type: "video/mp4" });
}

function makeSyntheticWebm(trackTypes: (1 | 2)[]): Blob {
  // Minimal EBML header + Segment + Tracks + TrackEntry + TrackType (0x83)
  const ebml = new Uint8Array(new ArrayBuffer(5));
  ebml.set([0x1a, 0x45, 0xdf, 0xa3, 0x80]);
  const entries = trackTypes.map((type) => {
    const entry = new Uint8Array(new ArrayBuffer(5));
    entry.set([0xae, 0x83, 0x83, 0x81, type]);
    return entry;
  });
  const tracksBody = concat(...entries);
  const tracksHead = new Uint8Array(new ArrayBuffer(5));
  tracksHead.set([0x16, 0x54, 0xae, 0x6b, 0x80 | tracksBody.length]);
  const tracks = concat(tracksHead, tracksBody);
  const segHead = new Uint8Array(new ArrayBuffer(5));
  segHead.set([0x18, 0x53, 0x80, 0x67, 0x80 | tracks.length]);
  const segment = concat(segHead, tracks);
  return new Blob([ebml, segment], { type: "video/webm" });
}

describe("video-compress helpers", () => {
  it("classifies video files by MIME or generic extension while leaving non-videos alone", () => {
    expect(isVideoFile({ name: "clip.mp4", type: "video/mp4" })).toBe(true);
    expect(isVideoFile({ name: "clip.mov", type: "video/quicktime" })).toBe(true);
    expect(isVideoFile({ name: "screen.MOV", type: "" })).toBe(true);
    expect(isVideoFile({ name: "demo.webm", type: "application/octet-stream" })).toBe(true);
    expect(isVideoFile({ name: "archive.zip", type: "application/zip" })).toBe(false);
    expect(isVideoFile({ name: "anim.gif", type: "image/gif" })).toBe(false);
    expect(isVideoFile({ name: "notes.mp4", type: "text/plain" })).toBe(false);
  });

  it("renames output filenames to match the encoded container", () => {
    expect(compressedVideoName("Screen Recording.mov", "mp4")).toBe("Screen Recording.mp4");
    expect(compressedVideoName("clip.mkv", "webm")).toBe("clip.webm");
    expect(compressedVideoName("rawvideo", "mp4")).toBe("rawvideo.mp4");
  });

  it("prefers H.264 MP4 with audio when supported and falls back to WebM", () => {
    expect(selectRecorderFormat(true, (m) => m === "video/mp4;codecs=avc1,opus" || m === "video/webm;codecs=vp9,opus"))
      .toEqual({ mimeType: "video/mp4;codecs=avc1,opus", ext: "mp4" });
    expect(selectRecorderFormat(true, (m) => m === "video/webm;codecs=vp9,opus"))
      .toEqual({ mimeType: "video/webm;codecs=vp9,opus", ext: "webm" });
    expect(selectRecorderFormat(false, (m) => m === "video/mp4;codecs=avc1"))
      .toEqual({ mimeType: "video/mp4;codecs=avc1", ext: "mp4" });
    expect(selectRecorderFormat(true, () => false)).toBeNull();
  });

  it("budgets bitrate from duration, preserves portrait orientation, never upscales, and rejects overly long clips", () => {
    // 5-minute 1080p landscape clip with audio
    const fiveMin = planVideoCompression({ width: 1920, height: 1080, duration: 300, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(fiveMin.width).toBe(1920);
    expect(fiveMin.height).toBe(1080);
    expect(fiveMin.audioBitsPerSecond).toBe(128_000);
    expect((fiveMin.videoBitsPerSecond + fiveMin.audioBitsPerSecond) * 300 / 8).toBeLessThanOrEqual(DEFAULT_VIDEO_LIMIT_BYTES * 0.91);

    // 45-minute 4K portrait clip with audio: steps down resolution while keeping portrait aspect ratio & even dims
    const longPortrait = planVideoCompression({ width: 2160, height: 3840, duration: 2700, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(longPortrait.height).toBeGreaterThan(longPortrait.width);
    expect(longPortrait.width % 2).toBe(0);
    expect(longPortrait.height % 2).toBe(0);
    expect(longPortrait.height).toBeLessThanOrEqual(960);
    expect(longPortrait.audioBitsPerSecond).toBe(64_000);

    // Small 640x360 clip is never upscaled
    const small = planVideoCompression({ width: 640, height: 360, duration: 10, hasAudio: false, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(small.width).toBe(640);
    expect(small.height).toBe(360);
    expect(small.audioBitsPerSecond).toBe(0);

    // Retry pass tightens budget and steps down resolution
    const retry = planVideoCompression({
      width: 1920, height: 1080, duration: 300, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES, budgetFactor: 0.6, tierStepDown: 1,
    });
    expect(retry.videoBitsPerSecond).toBeLessThan(fiveMin.videoBitsPerSecond);
    expect(retry.width).toBeLessThan(fiveMin.width);

    // 10-hour clip cannot fit within 200 MiB at minimum usable bitrate
    expect(() => planVideoCompression({ width: 1920, height: 1080, duration: 36_000, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES }))
      .toThrowError(VideoCompressError);
    try {
      planVideoCompression({ width: 1920, height: 1080, duration: 36_000, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    } catch (err) {
      expect((err as VideoCompressError).code).toBe("too_long");
    }
  });

  it("probes MP4/MOV and WebM container headers for audio tracks without reading full payloads", async () => {
    expect(await probeContainerAudio(makeSyntheticMp4(["vide", "soun"]))).toBe("audio");
    expect(await probeContainerAudio(makeSyntheticMp4(["vide"]))).toBe("silent");
    expect(await probeContainerAudio(makeSyntheticWebm([1, 2]))).toBe("audio");
    expect(await probeContainerAudio(makeSyntheticWebm([1]))).toBe("silent");
    expect(await probeContainerAudio(new Blob([new Uint8Array(32)]))).toBe("unknown");
  });

  it("passes through clips already within the upload cap without mutating the original", async () => {
    const small = new File([new Uint8Array(1024)], "clip.mp4", { type: "video/mp4" });
    const res = await compressVideoFile(small, { maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(res.compressed).toBe(false);
    expect(res.file).toBe(small);
    await expect(res.cleanup()).resolves.toBeUndefined();
  });

  it("rejects immediately when aborted or when MediaRecorder is unavailable", async () => {
    const big = new File([new Uint8Array(16)], "huge.mp4", { type: "video/mp4" });
    Object.defineProperty(big, "size", { value: DEFAULT_VIDEO_LIMIT_BYTES + 1024 });
    const ctl = new AbortController();
    ctl.abort();
    await expect(compressVideoFile(big, { signal: ctl.signal })).rejects.toMatchObject({ name: "AbortError" });

    // jsdom has no MediaRecorder by default -> fails cleanly with unsupported_browser
    await expect(compressVideoFile(big)).rejects.toMatchObject({ name: "VideoCompressError", code: "unsupported_browser" });
  });
});
