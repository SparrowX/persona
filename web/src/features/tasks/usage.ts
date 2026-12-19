// Separate reads keep task lists and detail available while a computer is offline or scanning a long transcript.
import { useEffect, useState } from "react";
import { api, credentialOwner, enc } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { hubHas, useStore } from "../../lib/store";
import type { TodoUsageDetail, TodoUsageList, TodoUsagePrices, TodoUsagePriceTable, TodoUsageSummary } from "../../lib/todo-usage-wire";
import { documentPage, visiblePoll } from "../../lib/visible-poll";

export interface UsageManager {
  owner: string;
  manager: string;
}

export interface UsageTarget extends UsageManager {
  id: string;
}

function options(owner: string, manager: string, signal?: AbortSignal) {
  return { headers: { [MANAGER_HEADER]: manager }, isAuthContextCurrent: () => owner === credentialOwner(), signal };
}

const priceChanges = new EventTarget();

export function readUsagePrices({ owner, manager }: UsageManager, signal: AbortSignal) {
  return api<TodoUsagePriceTable>("/usage/prices", options(owner, manager, signal));
}

export async function saveUsagePrices({ owner, manager }: UsageManager, prices: TodoUsagePrices) {
  const saved = await api<TodoUsagePriceTable>("/usage/prices", { ...options(owner, manager), method: "PUT", json: prices });
  if (owner === credentialOwner()) priceChanges.dispatchEvent(new Event(manager));
  return saved;
}

// Foreground only. A late error or result cannot replace an answer for a different manager or login.
function watch(owner: string, manager: string, read: (signal: AbortSignal) => void) {
  let active: AbortController | undefined;
  const refresh = () => {
    if (credentialOwner() !== owner || !documentPage.visible()) return;
    active?.abort();
    active = new AbortController();
    read(active.signal);
  };
  const stop = visiblePoll(refresh, 60_000, documentPage);
  priceChanges.addEventListener(manager, refresh);
  return () => {
    stop();
    active?.abort();
    priceChanges.removeEventListener(manager, refresh);
  };
}

type Listener = (value: TodoUsageSummary | undefined) => void;
interface Row {
  listeners: Set<Listener>;
  summary?: TodoUsageSummary;
}

// Only mounted cards participate, including open history folds in the optional workspace. Collect a render's
// subscriptions in one microtask. Managers can have matching task IDs, so each has its own batch and timer.
function newBatch(owner: string, manager: string) {
  const rows = new Map<string, Row>();
  let pending = new Set<string>();
  let queued = false;
  let current: AbortSignal | undefined;
  const queue = () => {
    if (queued) return;
    queued = true;
    queueMicrotask(() => {
      queued = false;
      const signal = current;
      if (!signal || signal.aborted || !documentPage.visible() || credentialOwner() !== owner) return;
      const ids = [...pending].filter((id) => rows.has(id));
      pending = new Set();
      for (let i = 0; i < ids.length; i += 100) {
        const part = ids.slice(i, i + 100);
        const targets = part.map((id) => [id, rows.get(id)] as const);
        const emit = (reply?: TodoUsageList) => {
          if (signal.aborted || credentialOwner() !== owner) return;
          for (const [id, row] of targets) {
            if (!row || rows.get(id) !== row) continue;
            row.summary = reply ? reply.todos[id] : row.summary && { ...row.summary, stale: true };
            row.listeners.forEach((listener) => listener(row.summary));
          }
        };
        void api<TodoUsageList>("/tasks/usage", { ...options(owner, manager, signal), query: { ids: part.join(",") } })
          .then(emit, () => emit());
      }
    });
  };
  const stop = watch(owner, manager, (signal) => {
    current = signal;
    pending = new Set(rows.keys());
    queue();
  });
  return { rows, stop, request(id: string) { pending.add(id); queue(); } };
}

const batches = new Map<string, ReturnType<typeof newBatch>>();

function subscribe({ owner, manager, id }: UsageTarget, listener: Listener) {
  const key = JSON.stringify([owner, manager]);
  const batch = batches.get(key) ?? newBatch(owner, manager);
  batches.set(key, batch);
  const row = batch.rows.get(id) ?? { listeners: new Set<Listener>(), summary: undefined };
  if (!batch.rows.has(id)) {
    batch.rows.set(id, row);
    batch.request(id);
  }
  row.listeners.add(listener);
  if (row.summary) listener(row.summary);
  return () => {
    row.listeners.delete(listener);
    if (!row.listeners.size) batch.rows.delete(id);
    if (!batch.rows.size) {
      batch.stop();
      batches.delete(key);
    }
  };
}

// Shared sessions receive the same hub features, but usage reads require owner credentials.
function useTaskUsageEnabled() {
  return useStore((s) => !s.readOnlySession && hubHas(s.features, "todo_usage_v1"));
}

export function useTaskUsageRow({ owner, manager, id }: UsageTarget) {
  const enabled = useTaskUsageEnabled();
  const key = JSON.stringify([owner, manager, id]);
  const [state, set] = useState<{ key: string; value?: TodoUsageSummary }>();
  useEffect(() => {
    if (enabled) return subscribe({ owner, manager, id }, (value) => set({ key, value }));
  }, [enabled, owner, manager, id, key]);
  return enabled && state?.key === key ? state.value : undefined;
}

export function useTaskUsageDetail({ owner, manager, id }: UsageTarget) {
  const enabled = useTaskUsageEnabled();
  const key = JSON.stringify([owner, manager, id]);
  const [state, set] = useState<{ key: string; value?: TodoUsageDetail; failed?: boolean }>();
  const [attempt, retry] = useState(0);
  useEffect(() => {
    if (!enabled) return;
    return watch(owner, manager, (signal) => {
      void api<TodoUsageDetail>(`/tasks/${enc(id)}/usage`, options(owner, manager, signal)).then(
        (value) => {
          if (!signal.aborted && credentialOwner() === owner) set({ key, value });
        },
        () => {
          if (!signal.aborted && credentialOwner() === owner) {
            set((last) => ({ key, value: last?.key === key ? last.value : undefined, failed: true }));
          }
        },
      );
    });
  }, [enabled, owner, manager, id, key, attempt]);
  if (!enabled || state?.key !== key) return undefined;
  return { ...state, retry: () => retry((n) => n + 1) };
}
