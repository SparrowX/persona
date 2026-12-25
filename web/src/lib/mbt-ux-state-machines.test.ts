import { describe, expect, it, vi } from "vitest";
import {
  assignAwaitingSteps,
  interactionAwaitsCall,
  resolveAwaitingCall,
  type AwaitingStepCandidate,
} from "./approval-wait";
import {
  canAutoLoadEarlier,
  canPinEndInLayout,
  createScrollWriterState,
  decideToEndStrategy,
  isScrollbarTrackPress,
  writeScrollTop,
  type ScrollMode,
  type ScrollbarPressInput,
  type ToEndStrategy,
} from "./chat-scroll-fsm";
import type { Interaction } from "./types";
import { runMbt, type MbtModel } from "../test/mbt-engine";

vi.mock("./ops", () => ({ apiOp: vi.fn() }));
const { ownerApprovalAttempt } = await import("./owner-approval");
type OwnerApprovalAttempt = ReturnType<typeof ownerApprovalAttempt>;

function compareObserved(observed: object, expected: object): string[] {
  const problems: string[] = [];
  for (const key of Object.keys(expected)) {
    const a = (observed as Record<string, unknown>)[key];
    const b = (expected as Record<string, unknown>)[key];
    const same = a === b || (typeof a === "object" && typeof b === "object" && a !== null && b !== null && JSON.stringify(a) === JSON.stringify(b));
    if (!same) problems.push(`${key}: observed ${JSON.stringify(a)} expected ${JSON.stringify(b)}`);
  }
  return problems;
}

// ---------------------------------------------------------------------------------------------------------------
// U4: chat-scroll-fsm. The reference model below is an independent restatement of the scroll contract (pin only in
// following mode, auto-load gating, to-end strategy thresholds, scrollbar gutter hit testing, clamped single writer).
// ---------------------------------------------------------------------------------------------------------------

const SCROLL_MAX = 2000;
const SCROLL_MODES: readonly ScrollMode[] = ["following", "reading", "jumping_to_end", "landing_target", "disclosure_anchored"];
const SCROLL_DISTANCES = [0, 1, 50, 320, 800, 1600, 2000, 2400, 3200, 5000] as const;
const SCROLL_TARGETS = [-50, 0, 100, 500, 1999, 2000, 2500] as const;

const SCROLLBAR_CASES: readonly ScrollbarPressInput[] = [
  { targetIsView: false, clientX: 1435, rectLeft: 0, rectRight: 1440, clientWidth: 1424, offsetWidth: 1440 },
  { targetIsView: true, clientX: 120, rectLeft: 0, rectRight: 1440, clientWidth: 1424, offsetWidth: 1440 },
  { targetIsView: true, clientX: 1430, rectLeft: 0, rectRight: 1440, clientWidth: 1424, offsetWidth: 1440 },
  { targetIsView: true, clientX: 1420, rectLeft: 0, rectRight: 1440, clientWidth: 1440, offsetWidth: 1440 },
  { targetIsView: true, clientX: 6, rectLeft: 0, rectRight: 1440, clientWidth: 1424, offsetWidth: 1440, dir: "rtl" },
  { targetIsView: true, clientX: 30, rectLeft: 0, rectRight: 1440, clientWidth: 1424, offsetWidth: 1440, dir: "rtl" },
  { targetIsView: true, clientX: 10, rectLeft: 0, rectRight: 1440, clientWidth: 1440, offsetWidth: 1440, dir: "rtl" },
  { targetIsView: true, clientX: 700, rectLeft: 260, rectRight: 1440, clientWidth: 1164, offsetWidth: 1180 },
  { targetIsView: true, clientX: 1430, rectLeft: 260, rectRight: 1440, clientWidth: 1164, offsetWidth: 1180 },
  { targetIsView: true },
];

type ScrollAction =
  | { kind: "set_mode"; mode: ScrollMode }
  | { kind: "scroll"; top: number }
  | { kind: "layout_pin" }
  | { kind: "auto_load_check" }
  | { kind: "load_earlier_done" }
  | { kind: "toggle_detached" }
  | { kind: "toggle_has_more" }
  | { kind: "toggle_first" }
  | { kind: "toggle_suppress" }
  | { kind: "toggle_pending" }
  | { kind: "toggle_loading" }
  | { kind: "toggle_replacing" }
  | { kind: "toggle_reduced_motion" }
  | { kind: "toggle_deferred_between" }
  | { kind: "toggle_client_height" }
  | { kind: "to_end_check"; distance: number }
  | { kind: "scrollbar_press"; input: ScrollbarPressInput }
  | { kind: "write_scroll"; target: number };

interface ScrollState {
  mode: ScrollMode;
  detached: boolean;
  scrollTop: number;
  hasMore: boolean;
  loadingEarlier: boolean;
  loading: boolean;
  replacing: boolean;
  first: boolean;
  suppressAutoEarlier: boolean;
  hasPendingEarlierRead: boolean;
  reducedMotion: boolean;
  clientHeight: number;
  hasDeferredBetween: boolean;
  writerTop: number;
  writerWrites: number;
  writerLastAt: number;
  pagesLoaded: number;
}

interface ScrollObserved {
  kind: ScrollAction["kind"];
  pinAllowed?: boolean;
  autoLoad?: boolean;
  strategy?: ToEndStrategy;
  trackPress?: boolean;
  writeClamped?: number;
  writerWrites?: number;
  writerLastAt?: number;
  scrollTop?: number;
}

function clampScroll(top: number): number {
  return Math.max(0, Math.min(SCROLL_MAX, top));
}

function initialScrollState(): ScrollState {
  return {
    mode: "following",
    detached: false,
    scrollTop: 0,
    hasMore: true,
    loadingEarlier: false,
    loading: false,
    replacing: false,
    first: false,
    suppressAutoEarlier: false,
    hasPendingEarlierRead: false,
    reducedMotion: false,
    clientHeight: 800,
    hasDeferredBetween: false,
    writerTop: 0,
    writerWrites: 0,
    writerLastAt: 0,
    pagesLoaded: 0,
  };
}

function referenceAutoLoad(state: ScrollState): boolean {
  if (state.mode === "jumping_to_end" || state.mode === "disclosure_anchored") return false;
  return (
    !state.detached &&
    state.scrollTop < 300 &&
    state.hasMore &&
    !state.loadingEarlier &&
    !state.loading &&
    !state.replacing &&
    !state.first &&
    !state.suppressAutoEarlier &&
    !state.hasPendingEarlierRead
  );
}

function referenceStrategy(state: ScrollState, distance: number): ToEndStrategy {
  if (state.reducedMotion || distance <= 0) return "instant";
  const longThreshold = Math.max(state.clientHeight * 2.5, 1600);
  if (state.hasDeferredBetween || distance > longThreshold) return "short_hop_glide";
  return "glide";
}

function referenceScrollbarPress(input: ScrollbarPressInput): boolean {
  if (!input.targetIsView) return false;
  if (input.clientX === undefined || input.rectLeft === undefined || input.rectRight === undefined || input.rectRight <= input.rectLeft) {
    return true;
  }
  const rtl = input.dir === "rtl";
  if (input.offsetWidth !== undefined && input.clientWidth !== undefined && input.offsetWidth > input.clientWidth) {
    return rtl ? input.clientX <= input.rectRight - input.clientWidth : input.clientX >= input.rectLeft + input.clientWidth;
  }
  return rtl ? input.clientX <= input.rectLeft + 24 : input.clientX >= input.rectRight - 24;
}

function referenceScroll(state: ScrollState, action: ScrollAction): { state: ScrollState; expected: ScrollObserved } {
  switch (action.kind) {
    case "set_mode": {
      const pinAllowed = action.mode === "following";
      return { state: { ...state, mode: action.mode }, expected: { kind: action.kind, pinAllowed } };
    }
    case "scroll":
      return { state: { ...state, scrollTop: action.top }, expected: { kind: action.kind, scrollTop: action.top } };
    case "layout_pin": {
      if (state.mode !== "following") {
        return {
          state,
          expected: {
            kind: action.kind,
            pinAllowed: false,
            writerWrites: state.writerWrites,
            writerLastAt: state.writerLastAt,
            scrollTop: state.scrollTop,
          },
        };
      }
      const now = 1000 + state.writerWrites;
      const clamped = clampScroll(SCROLL_MAX);
      return {
        state: { ...state, scrollTop: clamped, writerTop: clamped, writerWrites: state.writerWrites + 1, writerLastAt: now },
        expected: {
          kind: action.kind,
          pinAllowed: true,
          writeClamped: clamped,
          writerWrites: state.writerWrites + 1,
          writerLastAt: now,
          scrollTop: clamped,
        },
      };
    }
    case "auto_load_check": {
      const autoLoad = referenceAutoLoad(state);
      const next = {
        ...state,
        loadingEarlier: autoLoad ? true : state.loadingEarlier,
        pagesLoaded: autoLoad ? state.pagesLoaded + 1 : state.pagesLoaded,
      };
      return { state: next, expected: { kind: action.kind, autoLoad } };
    }
    case "load_earlier_done":
      return { state: { ...state, loadingEarlier: false }, expected: { kind: action.kind } };
    case "toggle_detached":
      return { state: { ...state, detached: !state.detached }, expected: { kind: action.kind } };
    case "toggle_has_more":
      return { state: { ...state, hasMore: !state.hasMore }, expected: { kind: action.kind } };
    case "toggle_first":
      return { state: { ...state, first: !state.first }, expected: { kind: action.kind } };
    case "toggle_suppress":
      return { state: { ...state, suppressAutoEarlier: !state.suppressAutoEarlier }, expected: { kind: action.kind } };
    case "toggle_pending":
      return { state: { ...state, hasPendingEarlierRead: !state.hasPendingEarlierRead }, expected: { kind: action.kind } };
    case "toggle_loading":
      return { state: { ...state, loading: !state.loading }, expected: { kind: action.kind } };
    case "toggle_replacing":
      return { state: { ...state, replacing: !state.replacing }, expected: { kind: action.kind } };
    case "toggle_reduced_motion":
      return { state: { ...state, reducedMotion: !state.reducedMotion }, expected: { kind: action.kind } };
    case "toggle_deferred_between":
      return { state: { ...state, hasDeferredBetween: !state.hasDeferredBetween }, expected: { kind: action.kind } };
    case "toggle_client_height":
      return { state: { ...state, clientHeight: state.clientHeight === 800 ? 1200 : 800 }, expected: { kind: action.kind } };
    case "to_end_check": {
      const strategy = referenceStrategy(state, action.distance);
      return { state, expected: { kind: action.kind, strategy } };
    }
    case "scrollbar_press":
      return { state, expected: { kind: action.kind, trackPress: referenceScrollbarPress(action.input) } };
    case "write_scroll": {
      const now = 1000 + state.writerWrites;
      const clamped = clampScroll(action.target);
      return {
        state: { ...state, scrollTop: clamped, writerTop: clamped, writerWrites: state.writerWrites + 1, writerLastAt: now },
        expected: {
          kind: action.kind,
          writeClamped: clamped,
          writerWrites: state.writerWrites + 1,
          writerLastAt: now,
          scrollTop: clamped,
        },
      };
    }
  }
}

function fakeScroller(initialTop: number): HTMLElement {
  let stored = clampScroll(initialTop);
  return {
    get scrollTop() {
      return stored;
    },
    set scrollTop(value: number) {
      stored = clampScroll(value);
    },
  } as unknown as HTMLElement;
}

const chatScrollModel: MbtModel<ScrollState, ScrollAction, ScrollObserved> = {
  name: "chat-scroll-fsm",
  initial: initialScrollState,
  actions: (state, rng) => [
    { kind: "set_mode", mode: rng.pick(SCROLL_MODES) },
    { kind: "scroll", top: rng.pick([0, 120, 280, 299, 300, 600, 1500]) },
    { kind: "layout_pin" },
    { kind: "auto_load_check" },
    { kind: "load_earlier_done" },
    { kind: "toggle_detached" },
    { kind: "toggle_has_more" },
    { kind: "toggle_first" },
    { kind: "toggle_suppress" },
    { kind: "toggle_pending" },
    { kind: "toggle_loading" },
    { kind: "toggle_replacing" },
    { kind: "toggle_reduced_motion" },
    { kind: "toggle_deferred_between" },
    { kind: "toggle_client_height" },
    { kind: "to_end_check", distance: rng.pick(SCROLL_DISTANCES) },
    { kind: "scrollbar_press", input: rng.pick(SCROLLBAR_CASES) },
    { kind: "write_scroll", target: rng.pick(SCROLL_TARGETS) },
    ...(state.mode === "following" ? [] : [{ kind: "layout_pin" as const }]),
  ],
  step: (state, action) => {
    const reference = referenceScroll(state, action);
    let observed: ScrollObserved;
    switch (action.kind) {
      case "set_mode":
        observed = { kind: action.kind, pinAllowed: canPinEndInLayout(action.mode) };
        break;
      case "scroll":
        observed = { kind: action.kind, scrollTop: action.top };
        break;
      case "layout_pin": {
        const allowed = canPinEndInLayout(state.mode);
        const writer = { ...createScrollWriterState(state.writerTop), programmaticWrites: state.writerWrites, lastWriteAt: state.writerLastAt };
        const now = 1000 + state.writerWrites;
        let clamped: number | undefined;
        if (allowed) clamped = writeScrollTop(fakeScroller(state.scrollTop), SCROLL_MAX, writer, now);
        observed = {
          kind: action.kind,
          pinAllowed: allowed,
          ...(clamped === undefined ? {} : { writeClamped: clamped }),
          writerWrites: writer.programmaticWrites,
          writerLastAt: writer.lastWriteAt,
          scrollTop: allowed ? (clamped ?? state.scrollTop) : state.scrollTop,
        };
        break;
      }
      case "auto_load_check":
        observed = {
          kind: action.kind,
          autoLoad: canAutoLoadEarlier({
            mode: state.mode,
            detached: state.detached,
            scrollTop: state.scrollTop,
            hasMore: state.hasMore,
            loadingEarlier: state.loadingEarlier,
            loading: state.loading,
            replacing: state.replacing,
            first: state.first,
            suppressAutoEarlier: state.suppressAutoEarlier,
            hasPendingEarlierRead: state.hasPendingEarlierRead,
          }),
        };
        break;
      case "to_end_check":
        observed = {
          kind: action.kind,
          strategy: decideToEndStrategy({
            distance: action.distance,
            clientHeight: state.clientHeight,
            hasDeferredBetween: state.hasDeferredBetween,
            reducedMotion: state.reducedMotion,
          }),
        };
        break;
      case "scrollbar_press":
        observed = { kind: action.kind, trackPress: isScrollbarTrackPress(action.input) };
        break;
      case "write_scroll": {
        const writer = { ...createScrollWriterState(state.writerTop), programmaticWrites: state.writerWrites, lastWriteAt: state.writerLastAt };
        const now = 1000 + state.writerWrites;
        const clamped = writeScrollTop(fakeScroller(state.scrollTop), action.target, writer, now);
        observed = {
          kind: action.kind,
          writeClamped: clamped,
          writerWrites: writer.programmaticWrites,
          writerLastAt: writer.lastWriteAt,
          scrollTop: clamped,
        };
        break;
      }
      default:
        observed = { kind: action.kind };
        break;
    }
    return { state: reference.state, observed };
  },
  reference: (state, action) => referenceScroll(state, action).expected,
  invariants: ({ stateBefore, stateAfter, action, observed, expected }) => {
    const problems = expected ? compareObserved(observed, expected) : [];
    if (action.kind === "layout_pin" && observed.pinAllowed === true && stateAfter.mode !== "following") {
      problems.push("layout pin must only happen in following mode");
    }
    if (action.kind === "auto_load_check" && observed.autoLoad === true) {
      if (!stateAfter.loadingEarlier) problems.push("an auto-load must mark loadingEarlier");
      if (stateAfter.pagesLoaded !== stateBefore.pagesLoaded + 1) problems.push("an auto-load must advance the page count by one");
    }
    if (action.kind === "write_scroll" && stateAfter.writerWrites !== stateBefore.writerWrites + 1) {
      problems.push("writeScrollTop must advance programmaticWrites by one");
    }
    if (stateAfter.pagesLoaded < stateBefore.pagesLoaded) problems.push("pagesLoaded must never regress");
    return problems;
  },
};

// ---------------------------------------------------------------------------------------------------------------
// U2: approval-wait. Permission cards and tool steps stay one-to-one; finished calls are never waiting; resolution
// follows the documented id-then-command policy.
// ---------------------------------------------------------------------------------------------------------------

type WaitSession = "s1" | "s2";
type WaitMachine = "m1" | "m2";

interface WaitStep extends AwaitingStepCandidate {
  sessionId: WaitSession;
  machineId: WaitMachine;
}

type WaitAction =
  | { kind: "add_step"; mode: "id" | "command" | "both" | "none"; session: WaitSession; machine: WaitMachine }
  | { kind: "add_card"; targetStep: number; mode: "id" | "command" | "none"; session: WaitSession; machine: WaitMachine }
  | { kind: "finish_step"; index: number }
  | { kind: "assign" }
  | { kind: "resolve"; cardIndex: number; stepIndex: number };

interface WaitState {
  cards: Interaction[];
  steps: WaitStep[];
  nextCard: number;
  nextStep: number;
}

interface WaitObserved {
  kind: WaitAction["kind"];
  awaiting?: string[];
  deterministic?: boolean;
  resolvedKey?: string | null;
  awaits?: boolean;
  finishedKey?: string;
}

function waitStepTime(index: number): string {
  return `2026-12-25T00:00:${String(index % 60).padStart(2, "0")}Z`;
}

function makeWaitStep(
  state: WaitState,
  mode: "id" | "command" | "both" | "none",
  session: WaitSession,
  machine: WaitMachine,
): WaitStep {
  const n = state.nextStep;
  const toolUseId = mode === "id" || mode === "both" ? `toolu_${n}` : undefined;
  const command = mode === "command" || mode === "both" ? `cmd_${n}` : undefined;
  return {
    key: `step_${n}`,
    ...(toolUseId ? { toolUseId } : {}),
    ...(command ? { command } : {}),
    hasResult: false,
    order: n,
    useTs: waitStepTime(n),
    sessionId: session,
    machineId: machine,
  };
}

function makeWaitCard(state: WaitState, action: Extract<WaitAction, { kind: "add_card" }>): Interaction {
  const base: Interaction = {
    id: `ix_${state.nextCard}`,
    machine_id: action.machine,
    session_id: action.session,
    kind: "permission",
    tool_name: "Bash",
    created_at: waitStepTime(state.nextCard),
  };
  const target = action.targetStep >= 0 ? state.steps[action.targetStep] : undefined;
  if (target && action.mode === "id" && target.toolUseId) return { ...base, tool_use_id: target.toolUseId };
  if (target && action.mode === "command" && target.command) return { ...base, tool_input: { command: target.command } };
  return { ...base, tool_input: { command: `unrelated_${state.nextCard}` } };
}

function referenceCardCommand(ix: Interaction): string {
  const value = ix.tool_input?.command ?? ix.tool_input?.cmd;
  if (Array.isArray(value)) return value.map((entry) => String(entry)).join(" ").trim();
  return typeof value === "string" ? value.trim() : "";
}

function referenceResolve(ix: Interaction, calls: readonly AwaitingStepCandidate[], includeFinished = false): AwaitingStepCandidate | null {
  if (ix.kind !== "permission") return null;
  const pool = includeFinished ? [...calls] : calls.filter((call) => !call.hasResult);
  if (ix.tool_use_id) {
    const byId = pool.filter((call) => call.toolUseId === ix.tool_use_id);
    if (byId.length === 1) return byId[0]!;
  }
  const command = referenceCardCommand(ix);
  if (!command) return null;
  const matches = pool
    .filter((call) => (call.command ?? "").trim() === command)
    .filter((call) => !ix.tool_use_id || !call.toolUseId || call.toolUseId === ix.tool_use_id)
    .map((call, order) => ({ call, order: call.order ?? order }))
    .sort((a, b) => {
      const ta = Date.parse(a.call.useTs ?? "") || 0;
      const tb = Date.parse(b.call.useTs ?? "") || 0;
      return ta !== tb ? ta - tb : a.order - b.order;
    });
  if (matches.length === 0) return null;
  if (matches.length === 1) return matches[0]!.call;
  const cardAt = Date.parse(ix.created_at ?? "") || 0;
  const atOrBefore = matches.filter(({ call }) => (Date.parse(call.useTs ?? "") || 0) <= cardAt);
  const finalPool = atOrBefore.length ? atOrBefore : matches;
  return finalPool[finalPool.length - 1]!.call;
}

function referenceAwaiting(cards: readonly Interaction[], steps: readonly AwaitingStepCandidate[]): string[] {
  const awaiting = new Set<string>();
  const claimed = new Set<string>();
  const ordered = [...cards].sort((a, b) => Number(Boolean(b.tool_use_id)) - Number(Boolean(a.tool_use_id)));
  for (const ix of ordered) {
    const available = steps.filter((step) => !claimed.has(step.key));
    const chosen = referenceResolve(ix, available, true);
    if (!chosen) continue;
    claimed.add(chosen.key);
    if (!chosen.hasResult) awaiting.add(chosen.key);
  }
  return [...awaiting].sort();
}

function referenceAwaits(ix: Interaction, step: WaitStep): boolean {
  if (ix.kind !== "permission" || ix.session_id !== step.sessionId || ix.machine_id !== step.machineId) return false;
  if (step.hasResult) return false;
  if (ix.tool_use_id && step.toolUseId) return ix.tool_use_id === step.toolUseId;
  const command = referenceCardCommand(ix);
  return Boolean(command) && command === (step.command ?? "").trim();
}

const approvalWaitModel: MbtModel<WaitState, WaitAction, WaitObserved> = {
  name: "approval-wait",
  initial: () => ({ cards: [], steps: [], nextCard: 0, nextStep: 0 }),
  actions: (state, rng) => {
    const list: WaitAction[] = [];
    if (state.steps.length < 4) {
      list.push({
        kind: "add_step",
        mode: rng.pick(["id", "command", "both", "none"] as const),
        session: rng.pick(["s1", "s2"] as const),
        machine: rng.pick(["m1", "m2"] as const),
      });
    }
    if (state.cards.length < 4) {
      list.push({
        kind: "add_card",
        targetStep: state.steps.length ? rng.int(state.steps.length) : -1,
        mode: rng.pick(["id", "command", "none"] as const),
        session: rng.pick(["s1", "s2"] as const),
        machine: rng.pick(["m1", "m2"] as const),
      });
    }
    if (state.steps.length > 0) list.push({ kind: "finish_step", index: rng.int(state.steps.length) });
    list.push({ kind: "assign" });
    if (state.cards.length > 0 && state.steps.length > 0) {
      list.push({ kind: "resolve", cardIndex: rng.int(state.cards.length), stepIndex: rng.int(state.steps.length) });
    }
    return list;
  },
  step: (state, action) => {
    switch (action.kind) {
      case "add_step": {
        const step = makeWaitStep(state, action.mode, action.session, action.machine);
        return { state: { ...state, steps: [...state.steps, step], nextStep: state.nextStep + 1 }, observed: { kind: action.kind } };
      }
      case "add_card": {
        const card = makeWaitCard(state, action);
        return { state: { ...state, cards: [...state.cards, card], nextCard: state.nextCard + 1 }, observed: { kind: action.kind } };
      }
      case "finish_step": {
        const step = state.steps[action.index]!;
        const steps = state.steps.map((candidate) => (candidate.key === step.key ? { ...candidate, hasResult: true } : candidate));
        return { state: { ...state, steps }, observed: { kind: action.kind, finishedKey: step.key } };
      }
      case "assign": {
        const first = [...assignAwaitingSteps(state.cards, state.steps)].sort();
        const second = [...assignAwaitingSteps(state.cards, state.steps)].sort();
        return {
          state,
          observed: { kind: action.kind, awaiting: first, deterministic: JSON.stringify(first) === JSON.stringify(second) },
        };
      }
      case "resolve": {
        const card = state.cards[action.cardIndex]!;
        const step = state.steps[action.stepIndex]!;
        const resolved = resolveAwaitingCall(card, state.steps);
        const awaits = interactionAwaitsCall(card, {
          machineId: step.machineId,
          sessionId: step.sessionId,
          ...(step.toolUseId ? { toolUseId: step.toolUseId } : {}),
          ...(step.command ? { command: step.command } : {}),
          hasResult: step.hasResult,
        });
        return { state, observed: { kind: action.kind, resolvedKey: resolved?.key ?? null, awaits } };
      }
    }
  },
  reference: (state, action) => {
    switch (action.kind) {
      case "finish_step":
        return { kind: action.kind, finishedKey: state.steps[action.index]!.key };
      case "assign":
        return { kind: action.kind, awaiting: referenceAwaiting(state.cards, state.steps), deterministic: true };
      case "resolve": {
        const card = state.cards[action.cardIndex]!;
        const step = state.steps[action.stepIndex]!;
        return {
          kind: action.kind,
          resolvedKey: referenceResolve(card, state.steps, false)?.key ?? null,
          awaits: referenceAwaits(card, step),
        };
      }
      default:
        return { kind: action.kind };
    }
  },
  invariants: ({ stateBefore, stateAfter, action, observed, expected }) => {
    const problems = expected ? compareObserved(observed, expected) : [];
    if (action.kind === "assign") {
      const awaiting = observed.awaiting ?? [];
      if (new Set(awaiting).size !== awaiting.length) problems.push("awaiting keys must be unique (one-to-one assignment)");
      if (awaiting.length > stateBefore.cards.length) problems.push("more awaiting steps than cards");
      const finished = new Set(stateBefore.steps.filter((step) => step.hasResult).map((step) => step.key));
      for (const key of awaiting) {
        if (finished.has(key)) problems.push(`finished call ${key} must never be awaiting`);
      }
      if (observed.deterministic !== true) problems.push("assignAwaitingSteps must be deterministic");
    }
    if (action.kind === "resolve") {
      const card = stateBefore.cards[action.cardIndex]!;
      const step = stateBefore.steps[action.stepIndex]!;
      if (observed.awaits === true && step.hasResult) problems.push("a finished call must never await its card");
      if (observed.awaits === true && card.tool_use_id && step.toolUseId && card.tool_use_id !== step.toolUseId) {
        problems.push("mismatched tool_use ids must never await");
      }
      if (observed.resolvedKey && observed.resolvedKey === step.key && step.hasResult) {
        problems.push("resolveAwaitingCall must not pick a finished call by default");
      }
    }
    if (stateAfter.steps.length < stateBefore.steps.length) problems.push("steps must never disappear");
    return problems;
  },
};

// ---------------------------------------------------------------------------------------------------------------
// U1: owner-approval attempt identity. One operation id survives retry/remount for the same card occurrence and
// never leaks across a different card id or created_at.
// ---------------------------------------------------------------------------------------------------------------

type ApprovalAction = { kind: "open_card" } | { kind: "new_version" } | { kind: "attempt" } | { kind: "remount" };

interface ApprovalCard {
  id: string;
  createdAt: string;
}

interface ApprovalState {
  cards: ApprovalCard[];
  active: number;
  known: { key: string; id: string }[];
  last: OwnerApprovalAttempt | null;
  next: number;
}

interface ApprovalObserved {
  kind: ApprovalAction["kind"];
  target?: string;
  createdAt?: string;
  attemptId?: string;
  reusedPrevious?: boolean;
  sameAsLast?: boolean | null;
  sameAsKnown?: boolean | null;
}

function approvalKey(card: ApprovalCard): string {
  return `${card.id}\u0000${card.createdAt}`;
}

function approvalInteraction(card: ApprovalCard): Interaction {
  return { id: card.id, machine_id: "m1", session_id: "s1", kind: "permission", created_at: card.createdAt };
}

function createOwnerApprovalModel(tag: string): MbtModel<ApprovalState, ApprovalAction, ApprovalObserved> {
  const createdAtOf = (n: number) => `2026-12-25T00:00:${String(n % 60).padStart(2, "0")}.${String(n).padStart(3, "0")}Z`;
  return {
    name: "owner-approval",
    initial: () => ({ cards: [], active: -1, known: [], last: null, next: 0 }),
    actions: (state, rng) => {
      const list: ApprovalAction[] = [];
      if (state.cards.length === 0 || state.cards.length < 6) list.push({ kind: "open_card" });
      if (state.cards.length > 0 && state.cards.length < 6) list.push({ kind: "new_version" });
      if (state.cards.length > 0) {
        list.push({ kind: "attempt" }, { kind: "remount" });
        if (rng.bool(0.3)) list.push({ kind: "attempt" });
      }
      return list;
    },
    step: (state, action) => {
      switch (action.kind) {
        case "open_card": {
          const card = { id: `oa_${tag}_${state.next}`, createdAt: createdAtOf(state.next) };
          return { state: { ...state, cards: [...state.cards, card], active: state.cards.length, next: state.next + 1 }, observed: { kind: action.kind } };
        }
        case "new_version": {
          const previousCard = state.cards[state.active]!;
          const card = { id: previousCard.id, createdAt: createdAtOf(state.next) };
          return { state: { ...state, cards: [...state.cards, card], active: state.cards.length, next: state.next + 1 }, observed: { kind: action.kind } };
        }
        case "attempt":
        case "remount": {
          const card = state.cards[state.active]!;
          const key = approvalKey(card);
          const knownBefore = state.known.find((entry) => entry.key === key);
          const previous = action.kind === "attempt" ? state.last : null;
          const attempt = ownerApprovalAttempt(approvalInteraction(card), previous);
          const known = knownBefore ? state.known : [...state.known, { key, id: attempt.id }];
          const observed: ApprovalObserved = {
            kind: action.kind,
            target: card.id,
            createdAt: card.createdAt,
            attemptId: attempt.id,
            reusedPrevious: action.kind === "attempt" && previous !== null && attempt === previous,
            sameAsKnown: knownBefore ? attempt.id === knownBefore.id : null,
            sameAsLast: state.last ? attempt.id === state.last.id : null,
          };
          return { state: { ...state, known, last: attempt }, observed };
        }
      }
    },
    reference: (state, action) => {
      if (action.kind === "open_card" || action.kind === "new_version") return { kind: action.kind };
      const card = state.cards[state.active]!;
      const key = approvalKey(card);
      const known = state.known.find((entry) => entry.key === key);
      const last = state.last;
      const reusedPrevious =
        action.kind === "attempt" && Boolean(last && last.target === card.id && last.createdAt === card.createdAt);
      const sameAsKnown = known ? true : null;
      const sameAsLast = last ? (reusedPrevious ? true : Boolean(known && known.id === last.id)) : null;
      return {
        kind: action.kind,
        target: card.id,
        createdAt: card.createdAt,
        reusedPrevious,
        sameAsKnown,
        sameAsLast,
      };
    },
    invariants: ({ stateBefore, action, observed, expected }) => {
      const problems = expected ? compareObserved(observed, expected) : [];
      if ((action.kind === "attempt" || action.kind === "remount") && !observed.attemptId) {
        problems.push("ownerApprovalAttempt must return a non-empty operation id");
      }
      if (observed.reusedPrevious === true && observed.sameAsLast !== true) {
        problems.push("a reused previous attempt must keep the same id");
      }
      if (observed.sameAsKnown === true && stateBefore.known.every((entry) => entry.id !== observed.attemptId)) {
        problems.push("a known card occurrence must reuse its recorded operation id");
      }
      return problems;
    },
  };
}

// ---------------------------------------------------------------------------------------------------------------

describe("real Web UX state machines (MBT)", () => {
  it("chat-scroll-fsm holds U4 scroll invariants over 100 seeds x 40 steps", () => {
    const coverage = {
      modes: new Set<ScrollMode>(),
      pinAllowed: 0,
      pinDenied: 0,
      autoLoadTrue: 0,
      autoLoadFalse: 0,
      strategies: new Set<ToEndStrategy>(),
      trackTrue: 0,
      trackFalse: 0,
      clampedWrites: 0,
      unclampedWrites: 0,
      steps: 0,
    };
    for (let i = 0; i < 100; i++) {
      const seed = 1000 + i;
      const result = runMbt(chatScrollModel, seed, { steps: 40 });
      expect(result.ok, `seed ${seed}: ${result.violation?.message ?? ""}`).toBe(true);
      expect(result.steps).toHaveLength(40);
      for (const step of result.steps) {
        coverage.steps++;
        const { action, observed } = step;
        if (action.kind === "set_mode") coverage.modes.add(action.mode);
        if (action.kind === "layout_pin") {
          if (observed.pinAllowed) coverage.pinAllowed++;
          else coverage.pinDenied++;
        }
        if (action.kind === "auto_load_check") {
          if (observed.autoLoad) coverage.autoLoadTrue++;
          else coverage.autoLoadFalse++;
        }
        if (action.kind === "to_end_check" && observed.strategy) coverage.strategies.add(observed.strategy);
        if (action.kind === "scrollbar_press") {
          if (observed.trackPress) coverage.trackTrue++;
          else coverage.trackFalse++;
        }
        if (action.kind === "write_scroll") {
          if (action.target < 0 || action.target > SCROLL_MAX) coverage.clampedWrites++;
          else coverage.unclampedWrites++;
        }
      }
    }
    expect(coverage.steps).toBe(4000);
    expect([...coverage.modes].sort()).toEqual([...SCROLL_MODES].sort());
    expect(coverage.pinAllowed).toBeGreaterThan(0);
    expect(coverage.pinDenied).toBeGreaterThan(0);
    expect(coverage.autoLoadTrue).toBeGreaterThan(0);
    expect(coverage.autoLoadFalse).toBeGreaterThan(0);
    expect([...coverage.strategies].sort()).toEqual(["glide", "instant", "short_hop_glide"]);
    expect(coverage.trackTrue).toBeGreaterThan(0);
    expect(coverage.trackFalse).toBeGreaterThan(0);
    expect(coverage.clampedWrites).toBeGreaterThan(0);
    expect(coverage.unclampedWrites).toBeGreaterThan(0);
  });

  it("approval-wait holds U2 one-to-one and finished-call invariants over 100 seeds x 40 steps", () => {
    const coverage = {
      awaitingNonEmpty: 0,
      awaitingEmpty: 0,
      resolved: 0,
      unresolved: 0,
      awaitsTrue: 0,
      awaitsFalse: 0,
      scopeMismatch: 0,
      scopeMismatchAwaitsFalse: 0,
      steps: 0,
    };
    for (let i = 0; i < 100; i++) {
      const seed = 2000 + i;
      const result = runMbt(approvalWaitModel, seed, { steps: 40 });
      expect(result.ok, `seed ${seed}: ${result.violation?.message ?? ""}`).toBe(true);
      expect(result.steps).toHaveLength(40);
      for (const step of result.steps) {
        coverage.steps++;
        if (step.action.kind === "assign") {
          if ((step.observed.awaiting ?? []).length > 0) coverage.awaitingNonEmpty++;
          else coverage.awaitingEmpty++;
        }
        if (step.action.kind === "resolve") {
          if (step.observed.resolvedKey) coverage.resolved++;
          else coverage.unresolved++;
          if (step.observed.awaits) coverage.awaitsTrue++;
          else coverage.awaitsFalse++;
          const card = step.stateBefore.cards[step.action.cardIndex]!;
          const candidate = step.stateBefore.steps[step.action.stepIndex]!;
          if (card.session_id !== candidate.sessionId || card.machine_id !== candidate.machineId) {
            coverage.scopeMismatch++;
            if (!step.observed.awaits) coverage.scopeMismatchAwaitsFalse++;
          }
        }
      }
    }
    expect(coverage.steps).toBe(4000);
    expect(coverage.awaitingNonEmpty).toBeGreaterThan(0);
    expect(coverage.awaitingEmpty).toBeGreaterThan(0);
    expect(coverage.resolved).toBeGreaterThan(0);
    expect(coverage.unresolved).toBeGreaterThan(0);
    expect(coverage.awaitsTrue).toBeGreaterThan(0);
    expect(coverage.awaitsFalse).toBeGreaterThan(0);
    expect(coverage.scopeMismatch).toBeGreaterThan(0);
    expect(coverage.scopeMismatchAwaitsFalse).toBeGreaterThan(0);
    expect(coverage.scopeMismatchAwaitsFalse).toBe(coverage.scopeMismatch);
  });

  it("owner-approval holds U1 operation-identity invariants over 100 seeds x 40 steps", () => {
    const coverage = { reused: 0, fresh: 0, sameAsKnownTrue: 0, sameAsKnownNull: 0, sameAsLastTrue: 0, sameAsLastFalse: 0, sameAsLastNull: 0, versions: 0 };
    for (let i = 0; i < 100; i++) {
      const seed = 3000 + i;
      const result = runMbt(createOwnerApprovalModel(`s${seed}`), seed, { steps: 40 });
      expect(result.ok, `seed ${seed}: ${result.violation?.message ?? ""}`).toBe(true);
      expect(result.steps).toHaveLength(40);
      for (const step of result.steps) {
        if (step.action.kind === "new_version") coverage.versions++;
        if (step.action.kind !== "attempt" && step.action.kind !== "remount") continue;
        if (step.observed.reusedPrevious) coverage.reused++;
        else coverage.fresh++;
        if (step.observed.sameAsKnown === true) coverage.sameAsKnownTrue++;
        else if (step.observed.sameAsKnown === null) coverage.sameAsKnownNull++;
        if (step.observed.sameAsLast === true) coverage.sameAsLastTrue++;
        else if (step.observed.sameAsLast === false) coverage.sameAsLastFalse++;
        else coverage.sameAsLastNull++;
      }
    }
    expect(coverage.reused).toBeGreaterThan(0);
    expect(coverage.fresh).toBeGreaterThan(0);
    expect(coverage.sameAsKnownTrue).toBeGreaterThan(0);
    expect(coverage.sameAsKnownNull).toBeGreaterThan(0);
    expect(coverage.sameAsLastTrue).toBeGreaterThan(0);
    expect(coverage.sameAsLastFalse).toBeGreaterThan(0);
    expect(coverage.sameAsLastNull).toBeGreaterThan(0);
    expect(coverage.versions).toBeGreaterThan(0);
  });
});
