import { describe, expect, it } from "vitest";
import { reconcileHistoryTail, type ReconcileTailInput } from "./transcript-reconcile";
import type { Item, ItemsPage } from "./types";

// A history whose end changed: the rows before the change stay, and the two join without a line twice or a line lost.
const at = (seq: number) => new Date(Date.parse("2026-11-28T08:00:00Z") + seq * 1000).toISOString();
const row = (id: string, seq: number, over: Partial<Item> = {}): Item => ({ id: `${id}#0`, seq, role: "assistant", kind: "text", text: `words of ${id}`, ts: at(seq), ...over });
const user = (id: string, seq: number, over: Partial<Item> = {}) => row(id, seq, { role: "user", ...over });
const lines = (items: readonly Item[]) => items.map((i) => `${i.seq}:${i.id}`);
const fold = (work: readonly Item[]): Item => ({
  id: `fold:${work[0]!.id}`, seq: work[0]!.seq, role: "assistant", kind: "fold", ts: work[0]!.ts,
  fold: { items: work.length, tools: work.length, thoughts: 0, through_seq: work.at(-1)!.seq, through_id: work.at(-1)!.id },
} as Item);

const older = [user("u1", 1), row("a1", 2), user("u2", 3), row("a2", 4)];
const read = (prevItems: Item[], items: Item[], over: Partial<Omit<ReconcileTailInput, "page">> & { page?: Partial<ItemsPage> } = {}) => reconcileHistoryTail({
  prevItems, prevHistory: "h1", prevCommittedToSeq: undefined, prevHasMore: true, expanded: new Map(), pushes: [], ...over,
  page: { history: "h2", has_more: true, to_seq: items.at(-1)?.seq, items, ...over.page },
});

describe("a history whose end changed", () => {
  const shown = [...older, user("u3", 5), row("a3", 6), user("u4", 7), row("step", 8), row("out", 9)];

  it("keeps the loaded rows and takes the page from the first line that differs", () => {
    const res = read(shown, [user("u3", 5), row("a3", 6), user("u4", 7), row("step-2", 8), row("out-2", 9), row("a4", 10)]);
    expect(res.reconciled && lines(res.items)).toEqual([...lines(shown.slice(0, 7)), "8:step-2#0", "9:out-2#0", "10:a4#0"]);
    expect(res).toMatchObject({ reconciled: true, nextHasMore: true, overlapEnd: 4, pageFirstSeq: 5, incomingCommitted: 10 });
  });

  it("drops only what a rewind took back", () => {
    const res = read(shown, [user("u2", 3), row("a2", 4), user("u3", 5), row("a3", 6)], { prevCommittedToSeq: 9, page: { committed_to_seq: 6 } });
    expect(res.reconciled && lines(res.items)).toEqual(lines(shown.slice(0, 6)));
  });

  it("does not join at a message that differs in its id, line, time or words, or that has no time", () => {
    const page = (over: Partial<Item>) => [user("u3", 5, over), row("a3-2", 6), user("u4", 7), row("step-2", 8)];
    expect(read(shown, page({})).reconciled).toBe(true);
    for (const over of [{ id: "u3-2#0" }, { ts: at(6) }, { ts: undefined }, { text: "other words" }]) {
      expect(read(shown, page(over)).reconciled, JSON.stringify(over)).toBe(false);
    }
    const untimed = shown.map((i) => (i.seq === 5 ? { ...i, ts: undefined } : i));
    expect(read(untimed, page({ ts: undefined })).reconciled).toBe(false);
  });

  it("does not join past what was recorded for good", () => {
    const page = [user("u3", 5), row("a3", 6), user("u4", 7), row("step-2", 8), row("out-2", 9)];
    expect(read(shown, page, { prevCommittedToSeq: 5 }).reconciled).toBe(true);
    expect(read(shown, page, { prevCommittedToSeq: 4 })).toEqual({ reconciled: false, reason: "no_committed_overlap" });
  });

  it("does not join at lines without a message of the user's among them", () => {
    const work = [...older, row("w1", 5), row("w2", 6), row("w3", 7)];
    expect(read(work, [row("w1", 5), row("w2-2", 6), row("w3", 7)]).reconciled).toBe(false);
  });

  it("does not join when a line came back under another number, or the page does not reach the end", () => {
    expect(read(shown, [user("u3", 5), row("a3-2", 6), row("a2", 8)]).reconciled).toBe(false);
    expect(read(shown, [user("u3", 5), row("a3-2", 6)], { page: { more_after: true } }).reconciled).toBe(false);
  });

  it("gives a placeholder the change falls into back to the page", () => {
    const work = [row("w1", 6), row("w2", 7), row("w3", 8)];
    const raw = [...older, user("u3", 5), ...work, row("a3", 9), user("u4", 10), row("a4", 11)];
    const grown = fold([...work.slice(0, 2), row("w3-2", 8)]);
    const res = read(raw, [user("u3", 5), grown, row("a3", 9), user("u4", 10), row("a4", 11)], { expanded: new Map([[grown.id, fold(work).fold]]) });
    expect(res.reconciled && lines(res.items)).toEqual([...lines(older), "5:u3#0", `6:${grown.id}`, "9:a3#0", "10:u4#0", "11:a4#0"]);
  });

  it("does not pass opened steps for a placeholder that only has their ends and counts", () => {
    const work = [row("w1", 6), row("w2", 7), row("w3", 8)];
    const raw = [...older, user("u3", 5), ...work, row("a3", 9), user("u4", 10), row("a4", 11)];
    const res = read(raw, [user("u3", 5), fold(work), row("a3", 9), user("u4", 10), row("a4-2", 11)], { expanded: new Map([[fold(work).id, fold(work).fold]]) });
    expect(res.reconciled && lines(res.items)).toEqual([...lines(older), "5:u3#0", `6:${fold(work).id}`, "9:a3#0", "10:u4#0", "11:a4-2#0"]);
    // the reader's opened steps further up are not in the page: they stay
    const up = read([user("u1", 1), ...[2, 3].map((seq) => row(`x${seq}`, seq)), row("a1", 4), ...raw.slice(4)], [user("u3", 5), fold(work), row("a3", 9), user("u4", 10), row("a4-2", 11)]);
    expect(up.reconciled && lines(up.items).slice(0, 5)).toEqual(["1:u1#0", "2:x2#0", "3:x3#0", "4:a1#0", "5:u3#0"]);
  });

  it("joins what was pushed after the page", () => {
    const res = read(shown, [user("u3", 5), row("a3", 6), user("u4", 7), row("step-2", 8)], { pushes: [row("out-2", 9), row("stale", 3)] });
    expect(res.reconciled && lines(res.items)).toEqual([...lines(shown.slice(0, 7)), "8:step-2#0", "9:out-2#0"]);
  });
});

describe("random histories", () => {
  /** A repeatable random source (mulberry32). */
  const random = (seed: number) => () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const numbered = (turns: Item[][]) => { let seq = 0; return turns.map((turn) => turn.map((i) => ({ ...i, seq: ++seq }))); };
  /** A turn as a page carries it: its work folded once it has ended. */
  const paged = (turn: Item[], raw: boolean): Item[] => {
    const work = turn.slice(1, -1);
    return raw || work.length < 2 ? turn : [turn[0]!, fold(work), turn.at(-1)!];
  };

  it("joins without a line twice or a line lost, and never across a line that is missing further up", () => {
    let joined = 0, refused = 0;
    for (let seed = 1; seed <= 3000; seed++) {
      const r = random(seed), int = (n: number) => Math.floor(r() * n);
      let n = 0;
      const message = (role: "user" | "assistant", k = ++n): Item => ({ ...row(`m${k}`, 0, { role }), ts: at(k) });
      const turns = Array.from({ length: 3 + int(6) }, () => [message("user"), ...Array.from({ length: int(5) }, () => message("assistant")), message("assistant")]);
      const before = numbered(turns);
      const open = before.map(() => r() < 0.4), from = int(before.length - 1);
      const newestFolded = r() < 0.5; // the hub folds the newest turn's work too, once it has ended
      // what the page did not say but the reader opened: the raw work, and the placeholder it stood for
      const expanded = new Map<string, Item["fold"]>();
      before.forEach((turn, i) => { const [, placeholder] = paged(turn, false); if (i >= from && open[i] && placeholder?.fold) expanded.set(placeholder.id, placeholder.fold); });
      const held = before.slice(from).flatMap((turn, i, all) => paged(turn, open[from + i]! || (i === all.length - 1 && !newestFolded)));

      const next = turns.map((turn) => [...turn]);
      const kind = int(4), last = next.at(-1)!;
      let shifted = false;
      if (kind === 0) {
        for (let k = 1 + int(last.length - 1); k < last.length; k++) last[k] = { ...last[k]!, id: `again-${last[k]!.id}` };
        const near = next.at(-2)!, k = 1 + int(near.length - 2);
        if (near.length > 3 && r() < 0.3) near[k] = { ...near[k]!, text: "told again" }; // a step the placeholder does not show
      }
      if (kind === 1) last.splice(1 + int(last.length - 1), 1 + int(2), ...Array.from({ length: int(4) }, () => message("assistant")));
      if (kind === 2) { // a rewind, to the end of a turn or into one
        next.splice(Math.max(2, next.length - 1 - int(3)));
        if (r() < 0.5) next.at(-1)!.splice(1 + int(next.at(-1)!.length - 1));
      }
      if (kind === 3) { // one line less, or more, in a turn before the page
        const early = next[int(next.length - 2)]!;
        if (r() < 0.5) early.splice(1, 1); else early.splice(1, 0, message("assistant"));
        shifted = true;
      }
      const after = numbered(next), form = (i: number) => paged(after[i]!, i === after.length - 1 && !newestFolded);
      const res = read(held, [after.length - 2, after.length - 1].flatMap(form), { expanded });
      if (shifted) {
        expect(res.reconciled, `seed ${seed}: joined across a missing line`).toBe(false);
        refused++;
        continue;
      }
      if (!res.reconciled) continue;
      joined++;
      expect(new Set(res.items.map((i) => i.id)).size).toBe(res.items.length);
      // a page that says nothing changed cannot tell of a step inside what the reader opened
      const quiet = JSON.stringify([after.length - 2, after.length - 1].flatMap(form)) === JSON.stringify([after.length - 2, after.length - 1].flatMap((i) => paged(before[i]!, i === before.length - 1 && !newestFolded)));
      // turn by turn what the new history says: opened steps stay before the page, and in it only when nothing in them changed
      let rest = res.items;
      for (let i = from; i < after.length; i++) {
        const same = JSON.stringify(after[i]) === JSON.stringify(before[i]), above = i < after.length - 2;
        const forms = above ? [paged(after[i]!, open[i]!)] : [form(i), ...(open[i] && (same || quiet) ? [before[i]!] : [])];
        const found = forms.find((want) => JSON.stringify(rest.slice(0, want.length)) === JSON.stringify(want));
        expect(found, `seed ${seed}, change ${kind}, turn ${i}: ${lines(rest).slice(0, 8).join(" ")}`).toBeDefined();
        rest = rest.slice(found!.length);
      }
      expect(lines(rest), `seed ${seed}, change ${kind}`).toEqual([]);
    }
    expect(joined).toBeGreaterThan(1500);
    expect(refused).toBeGreaterThan(500);
  });
});
