import { useLayoutEffect, useRef, useState } from "react";
import { cacheHitCounter, turnHitRate } from "../../../lib/session-insights";
import { launchedBy } from "../../../lib/task-association";
import { appendKey, isInterruptNotice, type ChatLine } from "../../../lib/turns";
import type { Item, TokenUsage } from "../../../lib/types";
import type { AgentStatusLineProps } from "./AgentStatusLine";

const SLICE_SIZE = 128;

// A background fold, a pending turn or another unmeasured tail must never fall
// through to an older reply.
function latestSegment(lines?: readonly ChatLine[]) {
  const tail = lines?.at(-1);
  const last = tail?.kind === "notice" && isInterruptNotice(tail.item) ? lines?.at(-2) : tail;
  return last?.kind === "segment" ? last.seg : undefined;
}

interface Turn {
  id: string;
  entries: readonly TokenUsage[];
  direct: ReturnType<typeof cacheHitCounter>;
  at: number;
  reports?: { total: ReturnType<typeof cacheHitCounter>; at: number; length: number };
}

function startCount(key: object, scope?: string) {
  return { key, scope, index: 0, offset: 0, total: cacheHitCounter(), turn: undefined as Turn | undefined };
}

// TurnUsage puts the segment's own immutable entries first, then lineUsage's
// attributed agent reports. A pure append may insert work before those reports,
// or change an earlier report's maximum without changing the array length.
function resumeTurn(prev: Turn | undefined, id: string, entries: readonly TokenUsage[], appended: boolean): Turn {
  if (prev?.id === id) {
    if (prev.entries === entries) return prev;
    if (appended && (!prev.at || prev.entries[prev.at - 1] === entries[prev.at - 1])) {
      prev.entries = entries;
      return prev;
    }
  }
  return { id, entries, direct: cacheHitCounter(), at: 0 };
}

function countTurn(turn: Turn, budget: number) {
  const { entries } = turn;
  while (turn.at < entries.length && !entries[turn.at].id) {
    if (budget-- <= 0) return undefined;
    turn.direct.add(entries[turn.at++]);
  }
  // A newly loaded call can also move an existing report into this segment.
  const length = entries.length - turn.at;
  if (turn.reports?.length !== length) turn.reports = length ? { total: cacheHitCounter(), at: 0, length } : undefined;
  const reports = turn.reports;
  while (reports && reports.at < length) {
    if (budget-- <= 0) return undefined;
    reports.total.add(entries[turn.at + reports.at++]);
  }
  return turnHitRate(turn.direct, reports?.total);
}

// The same associations as taskCalls and attachedAgentNotices. Ordinary tools
// don't change attribution. The chat projection already cached launch receipts.
function changesAttribution(item: Item) {
  return item.task || (item.kind === "tool_result" && item.tool_use_id && launchedBy(item)) ||
    (item.kind === "tool_use" && (item.tool_name === "Agent" || item.tool_name === "Task"));
}

/** One active transcript. A resumed engine filters the same source into a new
 * array on each push. Reuse its prefix only while the switch boundary holds. */
export function useStatusLineCache(items?: readonly Item[], lines?: readonly ChatLine[], stretch?: AgentStatusLineProps["stretch"]) {
  const segment = items && latestSegment(lines);
  const id = segment?.id;
  const entries = segment?.usage?.entries;
  const source = items && (stretch?.live.items ?? items);
  const scope = stretch?.scope;
  const progress = useRef<ReturnType<typeof startCount> | null>(null);
  const [result, setResult] = useState<{ rate: string | null; latest: string | null } | null>(null);

  useLayoutEffect(() => {
    if (!items || !source) {
      progress.current = null;
      setResult(null);
      return;
    }
    const key = appendKey(source);
    if (progress.current?.key !== key || progress.current.scope !== scope) progress.current = startCount(key, scope);
    const scan = progress.current;
    const turn = id && entries ? resumeTurn(scan.turn, id, entries, scan.index < items.length) : undefined;
    scan.turn = turn;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const run = () => {
      let budget = SLICE_SIZE;
      while (scan.index < items.length && budget-- > 0) {
        const item = items[scan.index];
        const direct = item.usage;
        const entry = direct?.[scan.offset] ?? item.fold?.usage?.[scan.offset - (direct?.length ?? 0)];
        // Reports and task associations can change the suffix even at the same length.
        if (turn?.reports && (entry?.id || (!scan.offset && changesAttribution(item)))) turn.reports = undefined;
        if (entry) {
          scan.total.add(entry);
          scan.offset++;
        } else {
          scan.index++;
          scan.offset = 0;
        }
      }
      if (scan.index < items.length) {
        if (timer === undefined) setResult(null);
        timer = setTimeout(run, 0);
        return;
      }
      const rate = scan.total.rate();
      // Publish the session rate even when the tooltip needs another slice.
      const value = turn && rate ? countTurn(turn, budget) : null;
      if (value === undefined) timer = setTimeout(run, 0);
      const latest = value ?? null;
      setResult(prev => prev && prev.rate === rate && prev.latest === latest ? prev : { rate, latest });
    };
    run();
    return () => clearTimeout(timer);
  }, [items, source, scope, id, entries]);

  return items ? result : null;
}
