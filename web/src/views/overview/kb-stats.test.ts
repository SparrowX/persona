import { describe, expect, it } from "vitest";
import { kbCountLabel, kbCountsPending, kbPendingRetryDelay, type KBStats } from "./kb-stats";

const total = (count: number) => `${count} entries`;
const label = (stats: Pick<KBStats, "entries" | "counts_ready" | "counts_pending">) =>
  kbCountLabel(stats, "Counting entries…", total);

describe("knowledge overview count state", () => {
  it("shows counting, not zero, before the first snapshot is ready", () => {
    const cold = { entries: { total: 0 }, counts_ready: false, counts_pending: true };
    expect(kbCountsPending(cold)).toBe(true);
    expect(label(cold)).toBe("Counting entries…");
    expect(label(cold)).not.toBe("0 entries");
  });

  it("still treats a not-ready response without an active refresh as pending", () => {
    const failedFirstScan = { entries: { total: 0 }, counts_ready: false, counts_pending: false };
    expect(label(failedFirstScan)).toBe("Counting entries…");
  });

  it("shows a genuine zero once counts are ready", () => {
    const empty = { entries: { total: 0 }, counts_ready: true, counts_pending: false };
    expect(kbCountsPending(empty)).toBe(false);
    expect(label(empty)).toBe("0 entries");
  });

  it("keeps showing the last completed counts while a later refresh is pending", () => {
    const refreshing = { entries: { total: 42 }, counts_ready: true, counts_pending: true };
    expect(label(refreshing)).toBe("42 entries");
  });

  it("treats omitted state fields from an older hub as synchronously ready", () => {
    const legacyZero: KBStats = { entries: { total: 0 } };
    expect(kbCountsPending(legacyZero)).toBe(false);
    expect(label(legacyZero)).toBe("0 entries");
  });

  it("backs off pending polling from 3 seconds to a 30-second ceiling", () => {
    expect([0, 1, 2, 3, 4, 10].map(kbPendingRetryDelay)).toEqual([3000, 6000, 12000, 30000, 30000, 30000]);
  });
});
