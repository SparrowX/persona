import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { evaluateRewindPoint, previewRewind, rewindToPoint, type RewindPoint, type RewindPointInput } from "./rewind-points";

const fixture = JSON.parse(readFileSync(resolve(__dirname, "../../../spec/fixtures/rewind-edit/rewind_points.json"), "utf8")) as {
  version: number;
  cases: { name: string; input: RewindPointInput; expected: RewindPoint }[];
};

describe("spec/fixtures/rewind-edit/rewind_points.json", () => {
  it("is version 1", () => {
    expect(fixture.version).toBe(1);
    expect(fixture.cases.length).toBeGreaterThanOrEqual(20);
  });
  for (const tc of fixture.cases) it(tc.name, () => expect(evaluateRewindPoint(tc.input)).toEqual(tc.expected));
});

describe("the calls", () => {
  afterEach(() => vi.unstubAllGlobals());
  const capture = (status = 200, body: unknown = {}) => {
    const sent: { url: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit) => {
      sent.push({ url: String(url), body: JSON.parse(String(init.body)) as Record<string, unknown> });
      return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    }));
    return sent;
  };

  it("asks for a preview with a value an older hub refuses, never with a field it would skip", async () => {
    const sent = capture(200, { target_item_id: "u2#0", turns: 1 });
    await previewRewind("m1", "s1", "u2#0");
    expect(sent[0].body).toEqual({ target_item_id: "u2#0", restore: "preview" });
  });

  it("names the point by its id alone and asks to stop only a running turn", async () => {
    const sent = capture();
    await rewindToPoint("m1", "s1", "u2#0", { stop: false, history: "h1", boundary: "last" });
    await rewindToPoint("m1", "s1", "u2#0", { stop: true });
    expect(sent.map((s) => s.body)).toEqual([
      { target_item_id: "u2#0", restore: "conversation", reason: "rewind", expected_history: "h1", expected_boundary: "last" },
      { target_item_id: "u2#0", restore: "conversation", reason: "rewind", stop: true },
    ]);
  });

  it("says that the turn did not stop in time, not that the chat changed", async () => {
    capture(409, { code: "rewind_busy", reason: "not_stopped", error: "busy" });
    await expect(rewindToPoint("m1", "s1", "u2#0", { stop: true })).rejects.toThrow(t("chat-rewind-list.error_not_stopped"));
    expect(t("chat-rewind-list.error_not_stopped")).not.toBe(t("chat-rewind-list.error_changed"));
  });

  it("says that the chat changed when the point moved or a turn began", async () => {
    capture(409, { code: "rewind_busy", error: "busy" });
    await expect(rewindToPoint("m1", "s1", "u2#0", { stop: false })).rejects.toThrow(t("chat-rewind-list.error_changed"));
  });
});
