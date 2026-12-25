import { describe, expect, it } from "vitest";
import type { Item } from "../../lib/types";
import { rewindTurns } from "./turns";

const item = (id: string, seq: number, over: Partial<Item>): Item => ({ id, seq, role: "user", kind: "text", ts: "2026-12-24T08:00:00Z", ...over }) as Item;

describe("rewindTurns", () => {
  it("lists every turn whoever started it, with its source, a line of words and the reply before it", () => {
    const turns = rewindTurns([
      item("u1#0", 1, { text: "first\nquestion" }),
      item("a1#0", 2, { role: "assistant", text: "an answer" }),
      item("u2#0", 3, { text: "raw words for the model", source: { kind: "supervision", title: "Fix the build" } }),
      item("a2#0", 4, { role: "assistant", text: "done" }),
      item("u3#0", 5, { text: "please look", source: { kind: "conversation", title: "Other", conversation_id: "c2" } }),
      item("u4#0", 6, { text: "daily", source: { kind: "patrol", title: "Morning check" } }),
      item("n1#0", 7, { role: "system", kind: "notice", text: "Build finished", wake: true }),
      item("t1#0", 8, { role: "user", kind: "tool_result", text: "ok" }),
    ]);
    expect(turns.map((x) => [x.id, x.source, x.preview, x.replyBefore])).toEqual([
      ["u1#0", "you", "first question", undefined],
      ["u2#0", "supervision", "Fix the build", "a1#0"],
      ["u3#0", "conversation", "please look", "a2#0"],
      ["u4#0", "scheduled", "Morning check", "a2#0"],
      ["n1#0", "background", "Build finished", "a2#0"],
    ]);
    expect(turns.filter((x) => x.text).map((x) => x.id)).toEqual(["u1#0"]);
  });

  it("starts no turn at a message taken in midway or taken back, and keeps the blocks of one message together", () => {
    const turns = rewindTurns([
      item("u1#0", 1, { kind: "image" }),
      item("u1#1", 1, { text: "with a picture" }),
      item("q#0", 2, { text: "typed while it worked", queued: true }),
      item("w#0", 3, { text: "taken back", withdrawn: true }),
    ]);
    expect(turns.map((x) => [x.id, x.preview, x.text, x.item.image_only])).toEqual([["u1#1", "with a picture", "with a picture", false]]);
  });
});
