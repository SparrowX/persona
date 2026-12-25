// @vitest-environment jsdom
// Neutral Health host client contracts (#41609):
// - default-manager isolation for reports, memory, conversations, and Health track dispatch
// - checkup report upload validation & sequential upload
// - strict dispatch payload building & external launcher rejection
// - HealthScopeWriteQueue serialization, queued-write abort on settled default-manager switch, and mid/scope invalidation
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { api } from "./api";
import { MAX_FILE } from "./attachments";
import {
  buildHealthDispatchPayload,
  deleteHealthMemory,
  deleteHealthReport,
  HealthScopeWriteQueue,
  listHealthMemory,
  listHealthReports,
  saveHealthTrackDispatch,
  StaleHealthScopeError,
  startHealthSpaceConversation,
  uploadHealthReports,
} from "./health-reports";
import {
  chooseManager,
  clearConfirmedDefault,
  confirmedDefaultManager,
  defaultKnown,
  defaultManager,
  resetManagerChoice,
  setRosterDefault,
  settleRosterDefault,
} from "./manager-choice";
import { createPrng, runMbtAsync, type AsyncMbtModel } from "../test/mbt-engine";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface SeenRequest {
  method: string;
  url: string;
  manager: string | null;
  body?: unknown;
}

const realFetch = globalThis.fetch;
let seen: SeenRequest[];

beforeEach(() => {
  seen = [];
  resetManagerChoice();
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input).replace(/^.*\/api\/v1/, "");
    const headers = new Headers(init?.headers);
    let body: unknown;
    if (typeof init?.body === "string") {
      try {
        body = JSON.parse(init.body);
      } catch {
        body = init.body;
      }
    }
    seen.push({
      method: init?.method ?? "GET",
      url,
      manager: headers.get("X-Persona-Manager"),
      body,
    });
    if (url.includes("/files?")) {
      const name = new URL(url, "http://persona.invalid").searchParams.get("name") ?? "report.pdf";
      return new Response(JSON.stringify({ path: `/health/reports/${name}` }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }
    return new Response(JSON.stringify({ reports: [], files: [], session: { session_id: "c1", machine_id: "mac-a" }, slug: "health", revision: 2 }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  }) as typeof fetch;
});

afterEach(() => {
  globalThis.fetch = realFetch;
  resetManagerChoice();
});

describe("health host client default-manager isolation", () => {
  it("keeps Health conversations, memory, reports, and track dispatch isolated from a chosen non-default manager", async () => {
    chooseManager("m-1");
    seen.length = 0;

    // Control: an ordinary assistant request without space= sends the chosen manager header.
    await api("/assistant/memory");
    expect(seen.at(-1)?.manager).toBe("m-1");

    seen.length = 0;
    await startHealthSpaceConversation({ prompt: "Check my sleep" });
    await listHealthMemory();
    await deleteHealthMemory("sleep.md");
    await listHealthReports("mac-a");
    await deleteHealthReport("mac-a", "annual.pdf");
    await saveHealthTrackDispatch(1, { launcher: "codex", model: "gpt-5.4" });

    expect(seen.map((s) => `${s.method} ${s.url}`)).toEqual([
      "POST /assistant/conversations?space=health",
      "GET /assistant/memory?space=health",
      "DELETE /assistant/memory/sleep.md?space=health",
      "GET /machines/mac-a/health/reports",
      "DELETE /machines/mac-a/health/reports/annual.pdf",
      "PUT /assistant/tracks/health",
    ]);
    expect(seen.map((s) => s.manager)).toEqual([null, null, null, null, null, null]);
  });
});

describe("health report upload and dispatch payload helpers", () => {
  it("validates MAX_FILE before uploading and quotes paths with spaces", async () => {
    const oversized = new File(["x"], "huge.pdf", { type: "application/pdf" });
    Object.defineProperty(oversized, "size", { value: MAX_FILE + 1 });
    await expect(uploadHealthReports("mac-a", [oversized])).rejects.toThrow();
    expect(seen).toEqual([]);

    const f1 = new File(["a"], "annual checkup.pdf", { type: "application/pdf" });
    const f2 = new File(["b"], "labs.png", { type: "image/png" });
    const prompt = await uploadHealthReports("mac-a", [f1, f2]);
    expect(seen.map((s) => `${s.method} ${s.url}`)).toEqual([
      "POST /machines/mac-a/files?name=annual%20checkup.pdf&dest=health",
      "POST /machines/mac-a/files?name=labs.png&dest=health",
    ]);
    expect(prompt).toContain("'/health/reports/annual checkup.pdf'");
    expect(prompt).toContain("/health/reports/labs.png");
  });

  it("buildHealthDispatchPayload drops runtime/channel when launcher is set and returns null when empty", () => {
    expect(buildHealthDispatchPayload({ launcher: "", runtime: "", channel: "", model: "", effort: "" })).toBeNull();
    expect(
      buildHealthDispatchPayload({ launcher: " codex ", runtime: "claude", channel: "gw", model: " gpt-5.4 ", effort: " high " }),
    ).toEqual({
      launcher: "codex",
      model: "gpt-5.4",
      effort: "high",
    });
    expect(
      buildHealthDispatchPayload({ launcher: "", runtime: " claude ", channel: " gw ", model: " opus ", effort: "" }),
    ).toEqual({
      runtime: "claude",
      channel: "gw",
      model: "opus",
    });
  });

  it("rejects external launchers before sending PUT /assistant/tracks/health", () => {
    const externalId = "persona_ext_0123456789abcdef0123456789abcdef";
    expect(() => saveHealthTrackDispatch(1, { launcher: externalId })).toThrow(/external launcher/i);
    expect(seen).toEqual([]);
  });
});

describe("HealthScopeWriteQueue manager and scope fencing", () => {
  it("aborts queued writes before dispatch and marks in-flight writes stale when settled default manager moves", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    const queue = new HealthScopeWriteQueue();
    const dispatched: Array<{ manager: string; id: string }> = [];
    let currentManager = "m1";
    const w1Gate = deferred<string>();

    try {
      const p1 = queue.enqueue(() => {
        dispatched.push({ manager: currentManager, id: "w1" });
        return w1Gate.promise;
      });
      const p2 = queue.enqueue(async () => {
        dispatched.push({ manager: currentManager, id: "w2" });
        return "w2-ok";
      });
      const p2Outcome = p2.then(() => "resolved", (err) => err);

      await Promise.resolve();
      expect(dispatched).toEqual([{ manager: "m1", id: "w1" }]);

      // Move settled default manager to m2 before w1 finishes.
      currentManager = "m2";
      setRosterDefault("m2");

      // Resolving w1 must mark it stale (current: false) and abort queued w2 before dispatch.
      w1Gate.resolve("w1-ok");
      const r1 = await p1;
      expect(r1).toEqual({ value: "w1-ok", current: false });
      expect(await p2Outcome).toBeInstanceOf(StaleHealthScopeError);
      expect(dispatched).toEqual([{ manager: "m1", id: "w1" }]);

      // New writes against m2 run cleanly and resolve current: true.
      const r3 = await queue.enqueue(async () => {
        dispatched.push({ manager: currentManager, id: "w3" });
        return "w3-ok";
      });
      expect(r3).toEqual({ value: "w3-ok", current: true });
      expect(dispatched).toEqual([
        { manager: "m1", id: "w1" },
        { manager: "m2", id: "w3" },
      ]);
    } finally {
      queue.dispose();
    }
  });

  it("aborts queued writes on explicit invalidation (e.g. machine mid switch)", async () => {
    const queue = new HealthScopeWriteQueue();
    const gate = deferred<string>();
    const dispatched: string[] = [];
    try {
      const p1 = queue.enqueue(() => {
        dispatched.push("mac-a-1");
        return gate.promise;
      });
      const p2 = queue.enqueue(async () => {
        dispatched.push("mac-a-2");
        return "done";
      });
      const p2Outcome = p2.then(() => "resolved", (err) => err);

      await Promise.resolve();
      queue.invalidate();
      gate.resolve("late-a");

      expect(await p1).toEqual({ value: "late-a", current: false });
      expect(await p2Outcome).toBeInstanceOf(StaleHealthScopeError);
      expect(dispatched).toEqual(["mac-a-1"]);
    } finally {
      queue.dispose();
    }
  });
});

// ---------------------------------------------------------------------------------------------------------------
// Bounded seeded model-based property tests for HealthScopeWriteQueue (REVIEW.md §1 New-FSM anti-rot, #41609).
//
// Independent reference model verifying every concurrency and fencing invariant across randomized operation
// sequences (`enqueue`, synchronous burst + fence, in-flight resolve/reject, `onDefaultManager` unsettled and
// settled transitions, `clearConfirmedDefault`, `invalidate`, and `dispose`) over deterministic Mulberry32 seeds:
// 1. Writes within the same scope dispatch strictly in submission order (at most one in flight per scope lane).
// 2. Advancing scope (settled default-manager move, `invalidate()`, or `dispose()`) aborts 100% of undispatched
//    queued writes with `StaleHealthScopeError` without ever invoking `send`.
// 3. Writes already in flight before scope advance or `dispose()` settle with `current: false` on resolution
//    (or propagate their own rejection error without masking).
// 4. Unsettled `onDefaultManager` events (`was.settled === false`) never advance scope or abort queued writes.
// 5. After `dispose()`, subsequent `onDefaultManager` events never advance `generation()`.
// ---------------------------------------------------------------------------------------------------------------

type ModelManagerId = "assistant" | "m1" | "m2" | "m3";
const MODEL_MANAGERS: readonly ModelManagerId[] = ["assistant", "m1", "m2", "m3"];

type WriteStatus = "pending" | "resolved" | "rejected_error" | "aborted_stale";
type FenceKind = "invalidate" | "set_default" | "settle_default" | "clear_confirmed" | "dispose";

type WriteQueueAction =
  | { kind: "enqueue"; id: number }
  | { kind: "enqueue_burst_then_fence"; ids: readonly number[]; fence: FenceKind; manager?: ModelManagerId }
  | { kind: "resolve_inflight"; id: number }
  | { kind: "reject_inflight"; id: number }
  | { kind: "set_default"; manager: ModelManagerId }
  | { kind: "settle_default" }
  | { kind: "clear_confirmed" }
  | { kind: "invalidate" }
  | { kind: "dispose" };

interface QueueModelState {
  scope: number;
  disposed: boolean;
  rosterDefault: ModelManagerId;
  defaultSettled: boolean;
  defaultConfirmed: boolean;
  inFlightIds: number[];
  totalWrites: number;
}

interface ObservedWriteSummary {
  id: number;
  laneId: number;
  sendCount: number;
  status: WriteStatus;
  value?: string;
  current?: boolean;
  resolvedAtGeneration?: number;
  errorMessage?: string;
}

interface QueueObserved {
  generation: number;
  disposed: boolean;
  rosterDefault: ModelManagerId;
  defaultSettled: boolean;
  defaultConfirmed: boolean;
  dispatchedByLane: Record<number, number[]>;
  writes: ObservedWriteSummary[];
}

interface RefWrite {
  readonly id: number;
  readonly laneId: number;
  readonly boundDefault: ModelManagerId | undefined;
  phase: "pending_head" | "queued" | "in_flight" | "resolved" | "rejected_error" | "aborted_stale";
  sendCount: number;
  value?: string;
  current?: boolean;
  resolvedAtGeneration?: number;
  errorMessage?: string;
}

interface RefState {
  scope: number;
  disposed: boolean;
  rosterDefault: ModelManagerId;
  defaultSettled: boolean;
  defaultConfirmed: boolean;
  lanes: Map<number, number[]>;
  submittedByLane: Map<number, number[]>;
  dispatchedByLane: Map<number, number[]>;
  writes: Map<number, RefWrite>;
}

interface ModelCoverage {
  totalWrites: number;
  sameScopeSerialDispatches: number;
  sameScopeRecoveryAfterReject: number;
  abortedBySettledDefault: number;
  abortedByInvalidate: number;
  abortedByDispose: number;
  abortedSyncBurstBeforeDispatch: number;
  resolvedCurrentTrue: number;
  resolvedCurrentFalse: number;
  rejectedInFlight: number;
  unsettledManagerNoOp: number;
  postDisposeManagerIgnored: number;
  crossScopeOverlapResolved: number;
}

async function flushMicrotasks(rounds: number): Promise<void> {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function isRefWriteStale(ref: RefState, w: RefWrite): boolean {
  return ref.scope !== w.laneId || (w.boundDefault !== undefined && ref.rosterDefault !== w.boundDefault);
}

function advanceRefLane(ref: RefState, laneId: number): void {
  const lane = ref.lanes.get(laneId);
  if (!lane) return;
  while (lane.length > 0) {
    const headId = lane[0]!;
    const head = ref.writes.get(headId)!;
    if (head.phase === "in_flight") return;
    if (isRefWriteStale(ref, head)) {
      head.phase = "aborted_stale";
      lane.shift();
      continue;
    }
    head.phase = "in_flight";
    head.sendCount = 1;
    const dispatched = ref.dispatchedByLane.get(laneId) ?? [];
    dispatched.push(head.id);
    ref.dispatchedByLane.set(laneId, dispatched);
    return;
  }
}

function advanceAllRefLanes(ref: RefState): void {
  for (const laneId of ref.lanes.keys()) {
    advanceRefLane(ref, laneId);
  }
}

function refEnqueueWrite(ref: RefState, id: number): void {
  const laneId = ref.scope;
  const lane = ref.lanes.get(laneId) ?? [];
  const submitted = ref.submittedByLane.get(laneId) ?? [];
  const w: RefWrite = {
    id,
    laneId,
    boundDefault: ref.defaultConfirmed ? ref.rosterDefault : undefined,
    phase: lane.length === 0 ? "pending_head" : "queued",
    sendCount: 0,
  };
  lane.push(id);
  submitted.push(id);
  ref.lanes.set(laneId, lane);
  ref.submittedByLane.set(laneId, submitted);
  if (!ref.dispatchedByLane.has(laneId)) ref.dispatchedByLane.set(laneId, []);
  ref.writes.set(id, w);
}

function refApplyFence(ref: RefState, fence: FenceKind, manager?: ModelManagerId): void {
  switch (fence) {
    case "invalidate":
      ref.scope++;
      return;
    case "dispose":
      ref.scope++;
      ref.disposed = true;
      return;
    case "settle_default":
      // manager-choice.ts emits was.settled === false when transitioning unsettled -> settled,
      // so HealthScopeWriteQueue never advances scope on settleRosterDefault().
      if (!ref.defaultSettled) ref.defaultSettled = true;
      return;
    case "set_default": {
      const target = manager ?? "assistant";
      const wasSettled = ref.defaultSettled;
      const wasConfirmed = ref.defaultConfirmed;
      const sameId = target === ref.rosterDefault;
      ref.defaultSettled = true;
      ref.defaultConfirmed = true;
      if (!sameId) ref.rosterDefault = target;
      const eventFired = !sameId || !wasSettled || !wasConfirmed;
      if (eventFired && wasSettled && !ref.disposed) ref.scope++;
      return;
    }
    case "clear_confirmed": {
      if (!ref.defaultConfirmed) return;
      ref.defaultConfirmed = false;
      if (ref.defaultSettled && !ref.disposed) ref.scope++;
      return;
    }
  }
}

function refSnapshotObserved(ref: RefState): QueueObserved {
  const dispatchedByLane: Record<number, number[]> = {};
  for (const [laneId, ids] of ref.dispatchedByLane.entries()) {
    dispatchedByLane[laneId] = [...ids];
  }
  const writes: ObservedWriteSummary[] = [...ref.writes.values()]
    .sort((a, b) => a.id - b.id)
    .map((w) => ({
      id: w.id,
      laneId: w.laneId,
      sendCount: w.sendCount,
      status:
        w.phase === "pending_head" || w.phase === "queued" || w.phase === "in_flight"
          ? "pending"
          : w.phase,
      ...(w.value !== undefined ? { value: w.value } : {}),
      ...(w.current !== undefined ? { current: w.current } : {}),
      ...(w.resolvedAtGeneration !== undefined ? { resolvedAtGeneration: w.resolvedAtGeneration } : {}),
      ...(w.errorMessage !== undefined ? { errorMessage: w.errorMessage } : {}),
    }));
  return {
    generation: ref.scope,
    disposed: ref.disposed,
    rosterDefault: ref.rosterDefault,
    defaultSettled: ref.defaultSettled,
    defaultConfirmed: ref.defaultConfirmed,
    dispatchedByLane,
    writes,
  };
}

function createHealthWriteQueueModelHarness(coverage: ModelCoverage) {
  resetManagerChoice();
  const queue = new HealthScopeWriteQueue();
  let sutDisposed = false;
  const sutDeferreds = new Map<number, Deferred<string>>();
  const sutWrites = new Map<number, ObservedWriteSummary>();
  const sutSubmittedByLane = new Map<number, number[]>();
  const sutDispatchedByLane = new Map<number, number[]>();
  const settledRejectInLane = new Set<number>();
  const countedAborts = new Set<number>();
  const laneFenceCause = new Map<number, "settled_default" | "invalidate" | "dispose">();

  const ref: RefState = {
    scope: 0,
    disposed: false,
    rosterDefault: "assistant",
    defaultSettled: false,
    defaultConfirmed: false,
    lanes: new Map(),
    submittedByLane: new Map(),
    dispatchedByLane: new Map(),
    writes: new Map(),
  };

  function sutEnqueueOne(id: number): void {
    const laneId = queue.generation();
    const d = deferred<string>();
    sutDeferreds.set(id, d);
    const entry: ObservedWriteSummary = { id, laneId, sendCount: 0, status: "pending" };
    sutWrites.set(id, entry);
    const submitted = sutSubmittedByLane.get(laneId) ?? [];
    submitted.push(id);
    sutSubmittedByLane.set(laneId, submitted);
    if (!sutDispatchedByLane.has(laneId)) sutDispatchedByLane.set(laneId, []);

    const promise = queue.enqueue(() => {
      entry.sendCount++;
      const dispatched = sutDispatchedByLane.get(laneId) ?? [];
      dispatched.push(id);
      sutDispatchedByLane.set(laneId, dispatched);
      if (dispatched.length > 1) coverage.sameScopeSerialDispatches++;
      if (settledRejectInLane.has(laneId)) coverage.sameScopeRecoveryAfterReject++;
      return d.promise;
    });

    void promise.then(
      (res) => {
        entry.status = "resolved";
        entry.value = res.value;
        entry.current = res.current;
        entry.resolvedAtGeneration = queue.generation();
        if (res.current) coverage.resolvedCurrentTrue++;
        else coverage.resolvedCurrentFalse++;
        if (laneId < queue.generation()) coverage.crossScopeOverlapResolved++;
      },
      (err: unknown) => {
        if (err instanceof StaleHealthScopeError) {
          entry.status = "aborted_stale";
        } else {
          entry.status = "rejected_error";
          entry.errorMessage = err instanceof Error ? err.message : String(err);
          settledRejectInLane.add(laneId);
          coverage.rejectedInFlight++;
        }
      },
    );
    coverage.totalWrites++;
  }

  function sutApplyFence(fence: FenceKind, manager?: ModelManagerId): void {
    const genBefore = queue.generation();
    switch (fence) {
      case "invalidate":
        queue.invalidate();
        break;
      case "dispose":
        sutDisposed = true;
        queue.dispose();
        break;
      case "settle_default":
        settleRosterDefault();
        break;
      case "set_default":
        setRosterDefault(manager ?? "assistant");
        break;
      case "clear_confirmed":
        clearConfirmedDefault();
        break;
    }
    if (queue.generation() > genBefore) {
      const cause =
        fence === "dispose" ? "dispose" : fence === "invalidate" ? "invalidate" : "settled_default";
      if (!laneFenceCause.has(genBefore)) laneFenceCause.set(genBefore, cause);
    }
  }

  function sutSnapshotObserved(): QueueObserved {
    const dispatchedByLane: Record<number, number[]> = {};
    for (const [laneId, ids] of sutDispatchedByLane.entries()) {
      dispatchedByLane[laneId] = [...ids];
    }
    const writes = [...sutWrites.values()]
      .sort((a, b) => a.id - b.id)
      .map((w) => ({ ...w }));
    return {
      generation: queue.generation(),
      disposed: sutDisposed,
      rosterDefault: defaultManager() as ModelManagerId,
      defaultSettled: defaultKnown(),
      defaultConfirmed: confirmedDefaultManager() !== undefined,
      dispatchedByLane,
      writes,
    };
  }

  function sutState(): QueueModelState {
    const inFlightIds = [...sutWrites.values()]
      .filter((w) => w.sendCount === 1 && w.status === "pending")
      .map((w) => w.id)
      .sort((a, b) => a - b);
    return {
      scope: queue.generation(),
      disposed: sutDisposed,
      rosterDefault: defaultManager() as ModelManagerId,
      defaultSettled: defaultKnown(),
      defaultConfirmed: confirmedDefaultManager() !== undefined,
      inFlightIds,
      totalWrites: sutWrites.size,
    };
  }

  const flushRounds = () => Math.max(16, (sutWrites.size + 4) * 4);

  const model: AsyncMbtModel<QueueModelState, WriteQueueAction, QueueObserved> = {
    name: "HealthScopeWriteQueue",
    initial: () => sutState(),
    actions(state, rng, stepIndex) {
      const choices: WriteQueueAction[] = [];
      const nextId = state.totalWrites + 1;
      if (!state.disposed) {
        choices.push({ kind: "enqueue", id: nextId });
        choices.push({ kind: "enqueue", id: nextId });
        const burstCount = 1 + rng.int(3);
        const ids = Array.from({ length: burstCount }, (_, i) => nextId + i);
        const fenceChoices: FenceKind[] = state.defaultConfirmed
          ? ["invalidate", "set_default", "clear_confirmed", "dispose"]
          : state.defaultSettled
            ? ["invalidate", "set_default", "dispose"]
            : ["invalidate", "set_default", "settle_default"];
        const fence = rng.pick(fenceChoices);
        choices.push({
          kind: "enqueue_burst_then_fence",
          ids,
          fence,
          ...(fence === "set_default" ? { manager: rng.pick(MODEL_MANAGERS) } : {}),
        });
      }
      if (state.inFlightIds.length > 0) {
        const pickResolve = rng.pick(state.inFlightIds);
        const pickReject = rng.pick(state.inFlightIds);
        choices.push({ kind: "resolve_inflight", id: pickResolve });
        choices.push({ kind: "resolve_inflight", id: pickResolve });
        choices.push({ kind: "reject_inflight", id: pickReject });
      }
      choices.push({ kind: "set_default", manager: rng.pick(MODEL_MANAGERS) });
      if (!state.defaultSettled) {
        choices.push({ kind: "settle_default" });
      }
      if (state.defaultConfirmed) {
        choices.push({ kind: "clear_confirmed" });
      }
      choices.push({ kind: "invalidate" });
      if (!state.disposed && stepIndex >= 6) {
        choices.push({ kind: "dispose" });
      }
      return choices;
    },
    async step(_stateBefore, action) {
      switch (action.kind) {
        case "enqueue":
          sutEnqueueOne(action.id);
          break;
        case "enqueue_burst_then_fence":
          for (const id of action.ids) sutEnqueueOne(id);
          sutApplyFence(action.fence, action.manager);
          break;
        case "resolve_inflight":
          sutDeferreds.get(action.id)!.resolve(`ok-${action.id}`);
          break;
        case "reject_inflight":
          sutDeferreds.get(action.id)!.reject(new Error(`boom-${action.id}`));
          break;
        case "set_default":
          sutApplyFence("set_default", action.manager);
          break;
        case "settle_default":
          sutApplyFence("settle_default");
          break;
        case "clear_confirmed":
          sutApplyFence("clear_confirmed");
          break;
        case "invalidate":
          sutApplyFence("invalidate");
          break;
        case "dispose":
          sutApplyFence("dispose");
          break;
      }
      await flushMicrotasks(flushRounds());
      return { state: sutState(), observed: sutSnapshotObserved() };
    },
    reference(_stateBefore, action) {
      switch (action.kind) {
        case "enqueue":
          refEnqueueWrite(ref, action.id);
          break;
        case "enqueue_burst_then_fence":
          for (const id of action.ids) refEnqueueWrite(ref, id);
          refApplyFence(ref, action.fence, action.manager);
          break;
        case "resolve_inflight": {
          const w = ref.writes.get(action.id)!;
          w.phase = "resolved";
          w.value = `ok-${action.id}`;
          w.current = !isRefWriteStale(ref, w);
          w.resolvedAtGeneration = ref.scope;
          const lane = ref.lanes.get(w.laneId)!;
          lane.shift();
          break;
        }
        case "reject_inflight": {
          const w = ref.writes.get(action.id)!;
          w.phase = "rejected_error";
          w.errorMessage = `boom-${action.id}`;
          const lane = ref.lanes.get(w.laneId)!;
          lane.shift();
          break;
        }
        case "set_default":
          refApplyFence(ref, "set_default", action.manager);
          break;
        case "settle_default":
          refApplyFence(ref, "settle_default");
          break;
        case "clear_confirmed":
          refApplyFence(ref, "clear_confirmed");
          break;
        case "invalidate":
          refApplyFence(ref, "invalidate");
          break;
        case "dispose":
          refApplyFence(ref, "dispose");
          break;
      }
      advanceAllRefLanes(ref);
      return refSnapshotObserved(ref);
    },
    invariants({ stateBefore, action, observed, expected }) {
      const problems: string[] = [];
      if (!expected) return ["missing reference prediction"];

      if (observed.generation !== expected.generation) {
        problems.push(`generation mismatch: observed ${observed.generation}, expected ${expected.generation}`);
      }
      if (observed.disposed !== expected.disposed) {
        problems.push(`disposed mismatch: observed ${observed.disposed}, expected ${expected.disposed}`);
      }
      if (
        observed.rosterDefault !== expected.rosterDefault
        || observed.defaultSettled !== expected.defaultSettled
        || observed.defaultConfirmed !== expected.defaultConfirmed
      ) {
        problems.push(`manager-choice state diverged from model`);
      }
      if (JSON.stringify(observed.dispatchedByLane) !== JSON.stringify(expected.dispatchedByLane)) {
        problems.push(
          `dispatchedByLane mismatch: observed ${JSON.stringify(observed.dispatchedByLane)}, expected ${JSON.stringify(expected.dispatchedByLane)}`,
        );
      }
      if (JSON.stringify(observed.writes) !== JSON.stringify(expected.writes)) {
        problems.push(
          `writes mismatch: observed ${JSON.stringify(observed.writes)}, expected ${JSON.stringify(expected.writes)}`,
        );
      }

      // Explicit structural invariants (independent of differential equality):
      // 1. Strict per-scope FIFO serialization & at most one in-flight write per scope lane.
      for (const [laneId, submitted] of sutSubmittedByLane.entries()) {
        const dispatched = observed.dispatchedByLane[laneId] ?? [];
        if (dispatched.length > submitted.length) {
          problems.push(`lane ${laneId} dispatched more writes than submitted`);
        }
        for (let i = 0; i < dispatched.length; i++) {
          if (dispatched[i] !== submitted[i]) {
            problems.push(`lane ${laneId} violated FIFO dispatch order at index ${i}: got ${dispatched[i]}, submitted ${submitted[i]}`);
          }
        }
        const inFlightInLane = observed.writes.filter((w) => w.laneId === laneId && w.sendCount === 1 && w.status === "pending");
        if (inFlightInLane.length > 1) {
          problems.push(`lane ${laneId} had ${inFlightInLane.length} concurrent in-flight writes`);
        }
      }

      // 2. Every aborted_stale write never invoked send(); every resolved/rejected write invoked send() once.
      for (const w of observed.writes) {
        if (w.status === "aborted_stale" && w.sendCount !== 0) {
          problems.push(`write ${w.id} aborted stale after calling send() ${w.sendCount} times`);
        }
        if ((w.status === "resolved" || w.status === "rejected_error") && w.sendCount !== 1) {
          problems.push(`write ${w.id} settled as ${w.status} with sendCount=${w.sendCount}`);
        }
        if (w.status === "resolved" && w.resolvedAtGeneration !== undefined && w.laneId < w.resolvedAtGeneration && w.current !== false) {
          problems.push(
            `stale-lane write ${w.id} (lane ${w.laneId} < resolvedAtGen ${w.resolvedAtGeneration}) resolved with current=${String(w.current)}`,
          );
        }
      }

      // 3. Unsettled onDefaultManager events must never advance scope or abort queued writes.
      const newlyAborted = observed.writes.filter((w) => w.status === "aborted_stale" && !countedAborts.has(w.id));

      const isUnsettledManagerEvent =
        !stateBefore.defaultSettled
        && (action.kind === "settle_default"
          || action.kind === "set_default"
          || (action.kind === "enqueue_burst_then_fence" && (action.fence === "settle_default" || action.fence === "set_default")));
      if (isUnsettledManagerEvent) {
        coverage.unsettledManagerNoOp++;
        if (observed.generation !== stateBefore.scope) {
          problems.push(`unsettled manager event advanced scope from ${stateBefore.scope} to ${observed.generation}`);
        }
        if (newlyAborted.length > 0) {
          problems.push(`unsettled manager event aborted queued writes: ${newlyAborted.map((w) => w.id).join(",")}`);
        }
      }

      // 4. Post-dispose onDefaultManager events must never advance generation.
      const isPostDisposeManagerEvent =
        stateBefore.disposed
        && (action.kind === "set_default" || action.kind === "settle_default" || action.kind === "clear_confirmed");
      if (isPostDisposeManagerEvent) {
        coverage.postDisposeManagerIgnored++;
        if (observed.generation !== stateBefore.scope) {
          problems.push(`post-dispose manager event advanced scope from ${stateBefore.scope} to ${observed.generation}`);
        }
      }

      // Track non-vacuity coverage counters for each aborted write exactly once.
      for (const w of newlyAborted) {
        countedAborts.add(w.id);
        if (action.kind === "enqueue_burst_then_fence" && action.ids.includes(w.id)) {
          coverage.abortedSyncBurstBeforeDispatch++;
        }
        const cause = laneFenceCause.get(w.laneId);
        if (cause === "settled_default") coverage.abortedBySettledDefault++;
        else if (cause === "invalidate") coverage.abortedByInvalidate++;
        else if (cause === "dispose") coverage.abortedByDispose++;
      }

      return problems;
    },
  };

  async function drainRemainingInFlight(seed: number): Promise<void> {
    const rng = createPrng(seed ^ 0x9e3779b9);
    let guard = 0;
    while (guard++ < 128) {
      const currentState = sutState();
      if (currentState.inFlightIds.length === 0) break;
      const id = rng.pick(currentState.inFlightIds);
      const action: WriteQueueAction = rng.bool(0.7)
        ? { kind: "resolve_inflight", id }
        : { kind: "reject_inflight", id };
      const res = await model.step(currentState, action);
      const expected = await model.reference!(currentState, action);
      const problems = await model.invariants({
        stateBefore: currentState,
        stateAfter: res.state,
        action,
        observed: res.observed,
        expected,
        trace: [],
      });
      if (problems.length > 0) {
        throw new Error(`seed ${seed} drain failed on ${JSON.stringify(action)}: ${problems.join("; ")}`);
      }
    }
    const finalObserved = sutSnapshotObserved();
    const stillPending = finalObserved.writes.filter((w) => w.status === "pending");
    if (stillPending.length > 0) {
      throw new Error(`seed ${seed} left pending writes after drain: ${JSON.stringify(stillPending)}`);
    }
  }

  function cleanup(): void {
    queue.dispose();
    resetManagerChoice();
  }

  return { model, drainRemainingInFlight, cleanup };
}

describe("HealthScopeWriteQueue bounded seeded model-based property tests", () => {
  it("matches the reference write-fencing state machine across 160 deterministic seeds", async () => {
    const SEED_COUNT = 160;
    const STEPS_PER_SEED = 32;
    const coverage: ModelCoverage = {
      totalWrites: 0,
      sameScopeSerialDispatches: 0,
      sameScopeRecoveryAfterReject: 0,
      abortedBySettledDefault: 0,
      abortedByInvalidate: 0,
      abortedByDispose: 0,
      abortedSyncBurstBeforeDispatch: 0,
      resolvedCurrentTrue: 0,
      resolvedCurrentFalse: 0,
      rejectedInFlight: 0,
      unsettledManagerNoOp: 0,
      postDisposeManagerIgnored: 0,
      crossScopeOverlapResolved: 0,
    };

    for (let seed = 1; seed <= SEED_COUNT; seed++) {
      const harness = createHealthWriteQueueModelHarness(coverage);
      try {
        const result = await runMbtAsync(harness.model, seed, { steps: STEPS_PER_SEED });
        if (!result.ok) {
          const v = result.violation!;
          expect.fail(
            `seed ${seed} step ${v.stepIndex} (${JSON.stringify(v.action)}): ${v.invariant}\n`
            + `observed=${JSON.stringify(v.observed)}\nexpected=${JSON.stringify(v.expected)}`,
          );
        }
        await harness.drainRemainingInFlight(seed);
      } finally {
        harness.cleanup();
      }
    }

    // Non-vacuity guards: prove every critical transition and edge case was exercised across the seeded run.
    expect(coverage.totalWrites).toBeGreaterThan(1000);
    expect(coverage.sameScopeSerialDispatches).toBeGreaterThan(50);
    expect(coverage.sameScopeRecoveryAfterReject).toBeGreaterThan(20);
    expect(coverage.abortedBySettledDefault).toBeGreaterThan(20);
    expect(coverage.abortedByInvalidate).toBeGreaterThan(20);
    expect(coverage.abortedByDispose).toBeGreaterThan(20);
    expect(coverage.abortedSyncBurstBeforeDispatch).toBeGreaterThan(50);
    expect(coverage.resolvedCurrentTrue).toBeGreaterThan(50);
    expect(coverage.resolvedCurrentFalse).toBeGreaterThan(50);
    expect(coverage.rejectedInFlight).toBeGreaterThan(50);
    expect(coverage.unsettledManagerNoOp).toBeGreaterThan(50);
    expect(coverage.postDisposeManagerIgnored).toBeGreaterThan(50);
    expect(coverage.crossScopeOverlapResolved).toBeGreaterThan(50);
  });
});
