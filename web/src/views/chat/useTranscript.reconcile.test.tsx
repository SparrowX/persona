// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ItemsEvent } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import { clearMemoryPages, writeMemoryPage, feedCacheScope } from "../../lib/feed-cache";

interface Pending {
  url: string;
  resolve: (p: ItemsPage) => void;
  reject: (e: unknown) => void;
}
const calls: Pending[] = [];
const listeners = new Map<string, { items?: (e: ItemsEvent) => void; reconnected?: () => void }>();

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (url: string) => new Promise((resolve, reject) => calls.push({ url, resolve, reject })),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  listenSession: (mid: string, sid: string, h: { items?: (e: ItemsEvent) => void; reconnected?: () => void }) => {
    const k = `${mid}/${sid}`;
    listeners.set(k, h);
    return () => {
      listeners.delete(k);
    };
  },
  send: () => {},
}));

import { useTranscript, type Transcript } from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let shown: Transcript;

function Probe({ sid }: { sid: string }) {
  shown = useTranscript("m", sid);
  return null;
}

const render = (sid: string) => act(() => root.render(<Probe key={sid} sid={sid} />));
const item = (id: string, seq: number, text = id, role: Item["role"] = "assistant"): Item => ({
  id,
  seq,
  role,
  kind: "text",
  text,
});

async function answer(parts: string[], page: ItemsPage) {
  const i = calls.findIndex((c) => parts.every((p) => c.url.includes(p)));
  expect(i, `expected request matching ${parts.join(" ")}`).toBeGreaterThanOrEqual(0);
  const [c] = calls.splice(i, 1);
  await act(async () => {
    c.resolve(page);
    await vi.dynamicImportSettled();
  });
}

async function failCall(parts: string[], err = new Error("offline")) {
  const i = calls.findIndex((c) => parts.every((p) => c.url.includes(p)));
  expect(i, `expected request matching ${parts.join(" ")}`).toBeGreaterThanOrEqual(0);
  const [c] = calls.splice(i, 1);
  await act(async () => {
    c.reject(err);
    await vi.dynamicImportSettled();
  });
}

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem("persona.token", "tok");
  calls.length = 0;
  listeners.clear();
  clearMemoryPages();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearMemoryPages();
  localStorage.clear();
  vi.useRealTimers();
});

describe("useTranscript prefix-preserving tail reconciliation", () => {
  it("preserves earlier loaded pages, replaceEpoch, and contiguous WS cursor across projected tail graduation", async () => {
    render("agy-main");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      to_seq: 180,
      items: [
        item("u10#0", 175, "older visible prompt", "user"),
        item("a10#0", 176, "older visible reply"),
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(0);

    // Reader loads older history turns.
    act(() => void shown.loadEarlier());
    await answer(["before_seq=175"], {
      history: "agy:h1",
      has_more: true,
      items: [
        item("u1#0", 1, "very old prompt", "user"),
        item("a1#0", 2, "very old reply"),
      ],
    });
    expect(shown.items.map((i) => i.id)).toEqual(["u1#0", "a1#0", "u10#0", "a10#0", "u11#0", "a11#0"]);

    // Background turn streams synthetic steps 181..195 over WS under h1.
    const ws = listeners.get("m/agy-main")?.items!;
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-main",
        history: "agy:h1",
        from_seq: 180,
        to_seq: 195,
        items: [
          item("u12#0", 181, "bg prompt", "user"),
          item("syn#1", 182, "synthetic tool"),
          item("syn#2", 195, "synthetic final"),
        ],
      });
    });
    expect(shown.items.at(-1)?.seq).toBe(195);

    // Export graduates projected turn 12 to committed transcript: history rotates to agy:h2 and tail seqs shrink to 192.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-main",
        history: "agy:h2",
        from_seq: 0,
        to_seq: 192,
        items: [],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 192,
      items: [
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
        item("u12#0", 191, "bg prompt", "user"),
        item("a12#0", 192, "graduated bg answer"),
      ],
    });

    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);
    expect(shown.history).toBe("agy:h2");
    expect(shown.items.map((i) => `${i.seq}:${i.id}`)).toEqual([
      "1:u1#0",
      "2:a1#0",
      "175:u10#0",
      "176:a10#0",
      "179:u11#0",
      "180:a11#0",
      "191:u12#0",
      "192:a12#0",
    ]);

    // Subsequent WS push at seq 193 must attach contiguously without gap-fill triggers because covered was reset to 192.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-main",
        history: "agy:h2",
        from_seq: 192,
        to_seq: 193,
        items: [item("u13#0", 193, "next prompt", "user")],
      });
    });
    expect(shown.items.at(-1)?.seq).toBe(193);
    expect(calls).toHaveLength(0);
  });

  it("still bumps replaceEpoch and replaces fully on a real rewind below the committed watermark", async () => {
    render("agy-rewind");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      to_seq: 180,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
        item("u11#0", 179, "turn 11", "user"),
        item("a11#0", 180, "answer 11"),
      ],
    });
    act(() => void shown.loadEarlier());
    await answer(["before_seq=175"], {
      history: "agy:h1",
      has_more: true,
      items: [item("u1#0", 1, "old prompt", "user")],
    });

    const ws = listeners.get("m/agy-rewind")?.items!;
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-rewind",
        history: "agy:h2",
        from_seq: 0,
        to_seq: 176,
        items: [],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 176,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
      ],
    });

    expect(shown.replaceEpoch).toBe(1);
    expect(shown.reconcileEpoch).toBe(0);
    expect(shown.items.map((i) => i.id)).toEqual(["u10#0", "a10#0"]);
  });

  describe("a history whose end changed", () => {
    const timed = (id: string, seq: number, role: Item["role"] = "assistant", over: Partial<Item> = {}): Item =>
      ({ ...item(id, seq, `words of ${id}`, role), ts: new Date(Date.UTC(2026, 10, 28, 8, 0, seq)).toISOString(), ...over });
    const page = (history: string, items: Item[], over: Partial<ItemsPage> = {}): ItemsPage => ({ history, items, has_more: true, to_seq: items.at(-1)?.seq ?? 0, ...over });
    const early = [timed("u1#0", 1, "user"), timed("a1#0", 2)], middle = [timed("u2#0", 3, "user"), timed("a2#0", 4)];
    const newest = [timed("u3#0", 5, "user"), timed("a3#0", 6), timed("u4#0", 7, "user"), timed("a4#0", 8)];
    const told = (history: string, seq: number) => act(() => listeners.get("m/s")!.items!({ machine_id: "m", session_id: "s", history, from_seq: 0, to_seq: seq, items: [] }));
    const ids = () => shown.items.map((i) => i.id);

    async function open() {
      render("s");
      await answer(["turns=2"], page("h1", newest));
      act(() => void shown.loadEarlier());
      await answer(["before_seq=5"], page("h1", middle));
      expect(ids()).toEqual([...middle, ...newest].map((i) => i.id));
    }

    it.each([["two more", early], ["none", []]])("keeps the loaded rows, and the saved copy has no hole when older ones are read after it (%s)", async (_, older) => {
      await open();
      told("h2", 8);
      await answer(["turns=2"], page("h2", [...newest.slice(0, 3), timed("a4-2#0", 8)]));
      expect(shown.replaceEpoch).toBe(0);
      expect(ids()).toEqual(["u2#0", "a2#0", "u3#0", "a3#0", "u4#0", "a4-2#0"]);
      act(() => void shown.loadEarlier());
      await answer(["before_seq=3"], page("h2", older, { has_more: false, to_seq: 2 }));
      expect(ids()).toEqual([...older.map((i) => i.id), "u2#0", "a2#0", "u3#0", "a3#0", "u4#0", "a4-2#0"]);
      // left and opened again: the saved copy goes on without a gap and still knows that older lines are to be read
      render("other");
      await act(async () => { await vi.dynamicImportSettled(); });
      render("s");
      const seqs = shown.items.map((i) => i.seq);
      expect(seqs).toEqual(seqs.map((_, i) => seqs[0]! + i));
      expect(seqs.at(-1)).toBe(8);
      expect(seqs[0] === (older[0]?.seq ?? 3) || shown.hasMore).toBe(true);
    });

    it("takes back only what a rewind took back", async () => {
      await open();
      told("h2", 6);
      await answer(["turns=2"], page("h2", [...middle, ...newest.slice(0, 2)]));
      expect([shown.replaceEpoch, shown.reconcileEpoch]).toEqual([0, 1]);
      expect(ids()).toEqual(["u2#0", "a2#0", "u3#0", "a3#0"]);
    });

    it("reads a background round the reader opened in the page's range again, and keeps one before it", async () => {
      const round = (id: string, seq: number): Item => ({ ...timed(`fold:${id}`, seq), kind: "fold", text: undefined, fold: { items: 2, tools: 0, thoughts: 0, through_seq: seq + 1, through_id: `${id}-2#0`, scope: "background" } } as Item);
      const rows = [timed("u3#0", 5, "user"), round("b3", 6), timed("u4#0", 8, "user"), timed("a4#0", 9)];
      render("s");
      await answer(["turns=2"], page("h1", rows));
      act(() => void shown.loadEarlier());
      await answer(["before_seq=5"], page("h1", [timed("u2#0", 1, "user"), round("b2", 2), timed("a2#0", 4)]));
      for (const [fold, seq] of [[shown.items[1]!, 2], [rows[1]!, 6]] as const) {
        await act(async () => { void shown.expandBackgroundFold!(fold); await vi.dynamicImportSettled(); });
        await answer([`from_seq=${seq}&`], page("h1", [timed(`x${seq}#0`, seq), timed(`y${seq}#0`, seq + 1)]));
      }
      expect([...shown.backgroundFoldCache!.keys()]).toEqual(["fold:b2", "fold:b3"]);
      told("h2", 9);
      await answer(["turns=2"], page("h2", [...rows.slice(0, 3), timed("a4-2#0", 9)]));
      expect(ids().at(-1)).toBe("a4-2#0");
      expect([...shown.backgroundFoldCache!.keys()]).toEqual(["fold:b2"]);
      // asked for before the next change, and in after it: not kept either
      let late: Promise<unknown>;
      await act(async () => { late = shown.expandBackgroundFold!(rows[1]!); await vi.dynamicImportSettled(); });
      act(() => listeners.get("m/s")!.items!({ machine_id: "m", session_id: "s", ...page("h3", [...rows.slice(0, 3), timed("a4-3#0", 9)]), from_seq: 4 } as ItemsEvent));
      await act(async () => { await vi.dynamicImportSettled(); });
      expect(ids().at(-1)).toBe("a4-3#0");
      await answer(["from_seq=6&"], page("h2", [timed("x6#0", 6), timed("y6#0", 7)]));
      expect(await late!).toBeNull();
      expect([...shown.backgroundFoldCache!.keys()]).toEqual(["fold:b2"]);
    });

    it("drops steps asked for before the change, and reads them when asked again", async () => {
      const work = (id: string, seq: number): Item => ({ ...timed(`fold:${id}`, seq), kind: "fold", text: undefined, fold: { items: 2, tools: 2, thoughts: 0, through_seq: seq + 1, through_id: `${id}-2#0` } } as Item);
      const steps = (id: string, seq: number, told = "") => [timed(`${id}${told}#0`, seq), timed(`${id}-2#0`, seq + 1)];
      const first = work("w3", 6), second = work("w4", 10);
      const rows = [timed("u3#0", 5, "user"), first, timed("a3#0", 8), timed("u4#0", 9, "user"), second, timed("a4#0", 12)];
      render("s");
      await answer(["turns=2"], page("h1", rows));
      act(() => void shown.loadEarlier());
      await answer(["before_seq=5"], page("h1", middle, { items: [timed("u2#0", 1, "user"), work("w2", 2), timed("a2#0", 4)] }));
      let above: Promise<boolean | void>, below: Promise<boolean | void>;
      act(() => { above = shown.expandFold(shown.items[1]!); below = shown.expandFold(second); });
      // the whole new page comes over the socket while both reads are on their way
      act(() => listeners.get("m/s")!.items!({ machine_id: "m", session_id: "s", ...page("h2", [...rows.slice(0, 5), timed("a4-2#0", 12)]), from_seq: 4 } as ItemsEvent));
      await act(async () => { await vi.dynamicImportSettled(); });
      expect(ids()).toContain("a4-2#0");
      await answer(["from_seq=10"], page("h1", steps("w4", 10, "-old")));
      await answer(["from_seq=2&"], page("h1", steps("w2", 2)));
      expect([await above!, await below!]).toEqual([false, false]);
      expect(ids()).toEqual(["u2#0", "fold:w2", "a2#0", "u3#0", "fold:w3", "a3#0", "u4#0", "fold:w4", "a4-2#0"]);
      act(() => { above = shown.expandFold(shown.items[1]!); });
      await answer(["from_seq=2&"], page("h2", steps("w2", 2)));
      expect(await above!).toBe(true);
      expect(ids()).toEqual(["u2#0", "w2#0", "w2-2#0", "a2#0", "u3#0", "fold:w3", "a3#0", "u4#0", "fold:w4", "a4-2#0"]);
    });
  });

  it("drops unfolded from_seq:0 rewrite pushes and split >512KiB continuation frames without unfolding folds or leaking < pageFirstSeq items", async () => {
    render("agy-split");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      committed_to_seq: 180,
      to_seq: 180,
      items: [
        item("u10#0", 174, "older prompt", "user"),
        { id: "fold-10", seq: 175, role: "assistant", kind: "fold", fold: { items: 2, tools: 1, thoughts: 1, through_seq: 177, through_id: "tool10#0" } },
        item("a10#0", 178, "older reply"),
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
      ],
    });

    const ws = listeners.get("m/agy-split")?.items!;
    // Unfolded full-history rewrite push split across two frames (0..120 before commitPage, 120..192 arriving AFTER commitPage).
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 0,
        to_seq: 120,
        items: [
          item("unloaded#1", 1, "unloaded prompt", "user"),
          item("unloaded#2", 50, "unloaded step"),
        ],
      });
    });
    expect(calls.some((c) => c.url.includes("turns=2"))).toBe(true);

    // Also test a split continuation arriving BEFORE commitPage (0..176 skipped, 176..192 continuation with unfolded fold-10 steps).
    // Here send commitPage first so frame 2 arrives AFTER commitPage (`replacing === false`).
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      committed_to_seq: 192,
      to_seq: 192,
      items: [
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
        item("u12#0", 191, "graduated prompt", "user"),
        item("a12#0", 192, "graduated answer"),
      ],
    });

    // Late split continuation frame arriving AFTER commitPage with < pageFirstSeq and unfolded fold-10 items: must be dropped!
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 120,
        to_seq: 192,
        items: [
          item("unloaded#3", 121, "late unloaded step"),
          { id: "thought10#0", seq: 175, role: "assistant", kind: "thinking", text: "should stay folded" },
          { id: "tool10#0", seq: 177, role: "assistant", kind: "tool_use", tool_use_id: "tu_10", text: "tool" },
          item("u12#0", 191, "graduated prompt", "user"),
          item("a12#0", 192, "graduated answer"),
        ],
      });
    });

    // Rogue non-replay frame containing < itemsRef.current[0].seq items when hasMore=true must also be rejected.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 192,
        to_seq: 192,
        items: [item("rogue-pre#0", 10, "pre-page item")],
      });
    });

    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.hasMore).toBe(true);
    expect(shown.items.map((i) => i.id)).toEqual(["u10#0", "fold-10", "a10#0", "u11#0", "a11#0", "u12#0", "a12#0"]);

    // Subsequent genuine live push after 192 attaches cleanly.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 192,
        to_seq: 193,
        items: [item("u13#0", 193, "new turn", "user")],
      });
    });
    expect(shown.items.at(-1)?.id).toBe("u13#0");

    // Second rotation where a split continuation arrives BEFORE commitPage alongside an in-flight genuine push (195).
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h3",
        from_seq: 0,
        to_seq: 177,
        items: [
          item("unloaded#1", 1, "unloaded", "user"),
          { id: "thought10#0", seq: 175, role: "assistant", kind: "thinking", text: "must not unfold" },
        ],
      });
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h3",
        from_seq: 177,
        to_seq: 194,
        items: [
          { id: "tool10#0", seq: 177, role: "assistant", kind: "tool_use", tool_use_id: "tu_10", text: "must not unfold" },
          item("a13#0", 194, "graduated answer 13"),
        ],
      });
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h3",
        from_seq: 194,
        to_seq: 195,
        items: [item("u14#0", 195, "in-flight prompt", "user")],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h3",
      has_more: true,
      committed_to_seq: 194,
      to_seq: 194,
      items: [
        item("u12#0", 191, "graduated prompt", "user"),
        item("a12#0", 192, "graduated answer"),
        item("u13#0", 193, "new turn", "user"),
        item("a13#0", 194, "graduated answer 13"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(2);
    expect(shown.items.map((i) => i.id)).toEqual([
      "u10#0", "fold-10", "a10#0", "u11#0", "a11#0", "u12#0", "a12#0", "u13#0", "a13#0", "u14#0",
    ]);
  });

  it("does not inflate committedWatermark on WS replay omitting committed_to_seq, and respects explicit committed_to_seq", async () => {
    render("agy-proj");
    await answer(["turns=2"], {
      history: "agy:s1:projected:live1",
      has_more: true,
      committed_to_seq: 180,
      to_seq: 195,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed answer"),
        item("u12#0", 181, "projected prompt", "user"),
        item("syn#1", 195, "projected step"),
      ],
    });

    const ws = listeners.get("m/agy-proj")?.items!;
    // Reconnect WS backlog replay omits committed_to_seq while to_seq=195: watermark must remain 180, not inflate to 195.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-proj",
        history: "agy:s1:projected:live1",
        backlog: true,
        has_more: true,
        to_seq: 195,
        items: [
          item("u11#0", 179, "committed prompt", "user"),
          item("a11#0", 180, "committed answer"),
          item("u12#0", 181, "projected prompt", "user"),
          item("syn#1", 195, "projected step"),
        ],
      });
    });

    // Export graduates turn 12 to committed seq 192 (< 195, >= 180): must reconcile cleanly!
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-proj",
        history: "agy:s1:projected:export1",
        from_seq: 0,
        to_seq: 192,
        items: [],
      });
    });
    await answer(["turns=2"], {
      history: "agy:s1:projected:export1",
      has_more: true,
      to_seq: 192,
      items: [
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed answer"),
        item("u12#0", 191, "projected prompt", "user"),
        item("a12#0", 192, "graduated answer"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.items.at(-1)?.seq).toBe(192);

    // Explicit committed_to_seq on WS replay is honored.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-proj",
        history: "agy:s1:projected:export1",
        backlog: true,
        has_more: true,
        committed_to_seq: 192,
        to_seq: 198,
        items: [
          item("u11#0", 179, "committed prompt", "user"),
          item("a11#0", 180, "committed answer"),
          item("u12#0", 191, "projected prompt", "user"),
          item("a12#0", 192, "graduated answer"),
          item("u13#0", 193, "next projected", "user"),
          item("syn#2", 198, "next step"),
        ],
      });
    });
    act(() => {
      ws({ machine_id: "m", session_id: "agy-proj", history: "agy:s1:projected:export2", from_seq: 0, to_seq: 194, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:s1:projected:export2",
      has_more: true,
      to_seq: 194,
      items: [
        item("u12#0", 191, "projected prompt", "user"),
        item("a12#0", 192, "graduated answer"),
        item("u13#0", 193, "next projected", "user"),
        item("a13#0", 194, "graduated 13"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(2);
  });

  it("retains in-overlap expandFold across graduation and triggers after_seq pull on gapped WS pushes during graduation", async () => {
    vi.useFakeTimers();
    render("agy-fold");
    const foldInOverlap: Item = {
      id: "fold-11",
      seq: 179,
      role: "assistant",
      kind: "fold",
      fold: { items: 2, tools: 1, thoughts: 1, through_seq: 180, through_id: "tool11#0" },
    };
    const foldOutsideOverlap: Item = {
      id: "fold-tail",
      seq: 183,
      role: "assistant",
      kind: "fold",
      fold: { items: 1, tools: 1, thoughts: 0, through_seq: 184, through_id: "tool12#0" },
    };
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      committed_to_seq: 181,
      to_seq: 185,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
        item("u11#0", 178, "turn 11", "user"),
        foldInOverlap,
        item("a11#0", 181, "answer 11"),
        item("u12#0", 182, "turn 12", "user"),
        foldOutsideOverlap,
        item("syn#1", 185, "live tail"),
      ],
    });

    // Expand both folds before graduation.
    const expandA = shown.expandFold(foldInOverlap);
    await answer(["from_seq=179", "through_seq=180"], {
      items: [
        { id: "thought11#0", seq: 179, role: "assistant", kind: "thinking", text: "thought 11" },
        { id: "tool11#0", seq: 180, role: "assistant", kind: "tool_use", tool_use_id: "tu_11", text: "tool 11" },
      ],
    });
    expect(await expandA).toBe(true);

    const expandB = shown.expandFold(foldOutsideOverlap);
    await answer(["from_seq=183", "through_seq=184"], {
      items: [{ id: "tool12#0", seq: 183, role: "assistant", kind: "tool_use", tool_use_id: "tu_12", text: "tool 12" }],
    });
    expect(await expandB).toBe(true);

    // Graduation starts; meanwhile an in-flight gapped WS push (from_seq=195 > pageTo=192) arrives under agy:h2.
    const ws = listeners.get("m/agy-fold")?.items!;
    act(() => {
      ws({ machine_id: "m", session_id: "agy-fold", history: "agy:h2", from_seq: 0, to_seq: 192, items: [] });
      ws({
        machine_id: "m",
        session_id: "agy-fold",
        history: "agy:h2",
        from_seq: 195,
        to_seq: 196,
        items: [item("u14#0", 196, "gapped item", "user")],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      committed_to_seq: 192,
      to_seq: 192,
      items: [
        item("u11#0", 178, "turn 11", "user"),
        foldInOverlap,
        item("a11#0", 181, "answer 11"),
        item("u12#0", 191, "turn 12", "user"),
        item("a12#0", 192, "graduated answer 12"),
      ],
    });

    // In-overlap expanded fold is preserved; out-of-overlap fold was pruned; gapped item triggers after_seq=192 pull after 1500ms.
    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.items.map((i) => i.id)).toEqual([
      "u10#0", "a10#0", "u11#0", "thought11#0", "tool11#0", "a11#0", "u12#0", "a12#0", "u14#0",
    ]);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    await answer(["after_seq=192"], {
      history: "agy:h2",
      to_seq: 196,
      more_after: false,
      items: [item("u13#0", 194, "filled gap", "user"), item("u14#0", 196, "gapped item", "user")],
    });
    expect(shown.items.some((i) => i.id === "u13#0")).toBe(true);
  });

  it("does not let stale mount-time cached bounds disable tail reconciliation once authoritative history commits", async () => {
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "agy-stale-cache",
      items: [item("cached#1", 20, "stale cached")],
      hasMore: true,
      history: "agy:h0",
    });
    render("agy-stale-cache");
    // Initial authoritative page starts at seq 25 (> cached 20).
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      to_seq: 28,
      items: [item("u2#0", 25, "turn 2", "user"), item("a2#0", 28, "reply 2")],
    });
    act(() => void shown.loadEarlier());
    await answer(["before_seq=25"], {
      history: "agy:h1",
      has_more: false,
      items: [item("u1#0", 1, "turn 1", "user")],
    });

    const ws = listeners.get("m/agy-stale-cache")?.items!;
    act(() => {
      ws({ machine_id: "m", session_id: "agy-stale-cache", history: "agy:h2", from_seq: 0, to_seq: 30, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 30,
      items: [item("u2#0", 25, "turn 2", "user"), item("a2#0", 28, "reply 2"), item("a3#0", 30, "reply 3")],
    });

    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.replaceEpoch).toBe(1); // only from initial skip-cache replacement, not disabled on graduation
    expect(shown.hasMore).toBe(false);
    expect(shown.items.map((i) => i.id)).toEqual(["u1#0", "u2#0", "a2#0", "a3#0"]);
  });

  it("never reconciles against unverified cached or fallback history even after ready is true", async () => {
    // 1. Failed initial read leaving cached items with hasMore=false must NOT reconcile when real page arrives.
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "agy-unverified",
      items: [item("u2#0", 10, "cached prompt", "user"), item("a2#0", 11, "cached reply")],
      hasMore: false,
      history: "agy:h1",
    });
    render("agy-unverified");
    await failCall(["turns=2"], new Error("network down"));

    const wsA = listeners.get("m/agy-unverified")?.items!;
    act(() => {
      wsA({ machine_id: "m", session_id: "agy-unverified", history: "agy:h2", from_seq: 0, to_seq: 12, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 12,
      items: [item("u2#0", 10, "cached prompt", "user"), item("a2#0", 11, "cached reply"), item("a3#0", 12, "new reply")],
    });
    expect(shown.reconcileEpoch).toBe(0);
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);

    // 2. Degraded fallback initial read (has_more=false) must NOT reconcile on subsequent non-fallback history rotation.
    render("agy-fallback");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: false,
      fallback: true,
      to_seq: 11,
      items: [item("u2#0", 10, "fallback prompt", "user"), item("a2#0", 11, "fallback reply")],
    });
    const wsB = listeners.get("m/agy-fallback")?.items!;
    act(() => {
      wsB({ machine_id: "m", session_id: "agy-fallback", history: "agy:h2", from_seq: 0, to_seq: 12, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 12,
      items: [item("u2#0", 10, "fallback prompt", "user"), item("a2#0", 11, "fallback reply"), item("a3#0", 12, "real reply")],
    });
    expect(shown.reconcileEpoch).toBe(0);
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);
  });
});
