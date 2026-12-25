// Zero-dependency model-based testing (MBT) engine and deterministic counterexample shrinker.
//
// Test-only helper shared by Vitest unit tests and Playwright UI specs. It provides:
// - a deterministic seeded PRNG (Mulberry32) that accepts explicit integer seeds;
// - a typed model/command runner that executes bounded random action sequences and checks per-step invariants
//   against a reference model;
// - a deterministic 1-minimal sequence shrinker (ddmin + an optional per-action payload shrinker);
// - deterministic JSON serialization and validation for shared spec/fixtures counterexamples.

export type MaybePromise<T> = T | Promise<T>;

export interface Prng {
  readonly seed: number;
  /** Next float in [0, 1). */
  next(): number;
  /** Next integer in [0, maxExclusive). */
  int(maxExclusive: number): number;
  /** True with the given probability (default 0.5). */
  bool(probability?: number): boolean;
  /** Deterministic choice from a non-empty list. */
  pick<T>(items: readonly T[]): T;
}

function assertSeed(seed: number): number {
  if (!Number.isInteger(seed)) throw new RangeError(`mbt: seed must be an integer, got ${String(seed)}`);
  return seed >>> 0;
}

/** Mulberry32: tiny, fast, deterministic for a given 32-bit integer seed. */
export function createPrng(seed: number): Prng {
  let state = assertSeed(seed);
  const next = (): number => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  return {
    seed,
    next,
    int(maxExclusive: number): number {
      if (!Number.isInteger(maxExclusive) || maxExclusive <= 0) {
        throw new RangeError(`mbt: int() needs a positive integer bound, got ${String(maxExclusive)}`);
      }
      return Math.floor(next() * maxExclusive);
    },
    bool(probability = 0.5): boolean {
      return next() < probability;
    },
    pick<T>(items: readonly T[]): T {
      if (items.length === 0) throw new RangeError("mbt: pick() needs a non-empty list");
      return items[Math.floor(next() * items.length)]!;
    },
  };
}

export interface MbtTraceStep<State, Action, Observed> {
  index: number;
  action: Action;
  stateBefore: State;
  stateAfter: State;
  observed: Observed;
  expected?: Observed;
}

export interface MbtCheckInput<State, Action, Observed> {
  stateBefore: State;
  stateAfter: State;
  action: Action;
  observed: Observed;
  expected?: Observed;
  trace: readonly MbtTraceStep<State, Action, Observed>[];
}

export interface MbtModel<State, Action, Observed> {
  readonly name: string;
  initial(): State;
  /** Valid actions at the current state; the runner picks one with the seeded PRNG. */
  actions(state: State, rng: Prng, stepIndex: number): readonly Action[];
  /** Advance the system under test. */
  step(state: State, action: Action): { state: State; observed: Observed };
  /** Reference model prediction for the same action; omitted when invariants compute it themselves. */
  reference?(state: State, action: Action): Observed;
  /** Return one message per violated invariant; an empty list means the step holds. */
  invariants(input: MbtCheckInput<State, Action, Observed>): readonly string[];
  /** Optional payload shrinker: smaller candidate actions derived from `action`. */
  shrinkAction?(action: Action): readonly Action[];
}

export interface AsyncMbtModel<State, Action, Observed> {
  readonly name: string;
  initial(): MaybePromise<State>;
  actions(state: State, rng: Prng, stepIndex: number): MaybePromise<readonly Action[]>;
  step(state: State, action: Action): MaybePromise<{ state: State; observed: Observed }>;
  reference?(state: State, action: Action): MaybePromise<Observed>;
  invariants(input: MbtCheckInput<State, Action, Observed>): MaybePromise<readonly string[]>;
  shrinkAction?(action: Action): readonly Action[];
}

export interface MbtViolation<State, Action, Observed> {
  invariant: string;
  message: string;
  stepIndex: number;
  action: Action;
  stateBefore: State;
  stateAfter: State;
  observed: Observed;
  expected?: Observed;
}

export interface MbtRunResult<State, Action, Observed> {
  ok: boolean;
  seed?: number;
  steps: MbtTraceStep<State, Action, Observed>[];
  violation?: MbtViolation<State, Action, Observed>;
}

function violationOf<State, Action, Observed>(
  modelName: string,
  stepIndex: number,
  action: Action,
  stateBefore: State,
  stateAfter: State,
  observed: Observed,
  expected: Observed | undefined,
  messages: readonly string[],
): MbtViolation<State, Action, Observed> {
  const message = messages[0] ?? "invariant failed";
  return {
    invariant: `${modelName}: ${message}`,
    message,
    stepIndex,
    action,
    stateBefore,
    stateAfter,
    observed,
    expected,
  };
}

/** Replay a fixed action sequence against the model and stop at the first violated invariant. */
export function runSequence<State, Action, Observed>(
  model: MbtModel<State, Action, Observed>,
  actions: readonly Action[],
): MbtRunResult<State, Action, Observed> {
  let state = model.initial();
  const trace: MbtTraceStep<State, Action, Observed>[] = [];
  for (let index = 0; index < actions.length; index++) {
    const action = actions[index]!;
    const stateBefore = state;
    const result = model.step(stateBefore, action);
    const expected = model.reference ? model.reference(stateBefore, action) : undefined;
    const step: MbtTraceStep<State, Action, Observed> = {
      index,
      action,
      stateBefore,
      stateAfter: result.state,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
    };
    trace.push(step);
    const messages = model.invariants({
      stateBefore,
      stateAfter: result.state,
      action,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
      trace,
    });
    state = result.state;
    if (messages.length > 0) {
      return {
        ok: false,
        steps: trace,
        violation: violationOf(model.name, index, action, stateBefore, result.state, result.observed, expected, messages),
      };
    }
  }
  return { ok: true, steps: trace };
}

/** Replay a fixed action sequence against an async model (browser/network driven systems). */
export async function runSequenceAsync<State, Action, Observed>(
  model: AsyncMbtModel<State, Action, Observed>,
  actions: readonly Action[],
): Promise<MbtRunResult<State, Action, Observed>> {
  let state: State = (await model.initial()) as State;
  const trace: MbtTraceStep<State, Action, Observed>[] = [];
  for (let index = 0; index < actions.length; index++) {
    const action = actions[index]!;
    const stateBefore = state;
    const result = await model.step(stateBefore, action);
    const expected = model.reference ? await model.reference(stateBefore, action) : undefined;
    const step: MbtTraceStep<State, Action, Observed> = {
      index,
      action,
      stateBefore,
      stateAfter: result.state,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
    };
    trace.push(step);
    const messages = await model.invariants({
      stateBefore,
      stateAfter: result.state,
      action,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
      trace,
    });
    state = result.state;
    if (messages.length > 0) {
      return {
        ok: false,
        steps: trace,
        violation: violationOf(model.name, index, action, stateBefore, result.state, result.observed, expected, messages),
      };
    }
  }
  return { ok: true, steps: trace };
}

export interface MbtRunOptions {
  /** Maximum number of actions in the random trace. */
  steps: number;
}

function assertSteps(steps: number): number {
  if (!Number.isInteger(steps) || steps < 0) throw new RangeError(`mbt: steps must be a non-negative integer, got ${String(steps)}`);
  return steps;
}

/** Execute a bounded random action sequence for an explicit integer seed. */
export function runMbt<State, Action, Observed>(
  model: MbtModel<State, Action, Observed>,
  seed: number,
  options: MbtRunOptions,
): MbtRunResult<State, Action, Observed> {
  const rng = createPrng(seed);
  const limit = assertSteps(options.steps);
  let state = model.initial();
  const trace: MbtTraceStep<State, Action, Observed>[] = [];
  for (let index = 0; index < limit; index++) {
    const choices = model.actions(state, rng, index);
    if (choices.length === 0) break;
    const action = rng.pick(choices);
    const stateBefore = state;
    const result = model.step(stateBefore, action);
    const expected = model.reference ? model.reference(stateBefore, action) : undefined;
    const step: MbtTraceStep<State, Action, Observed> = {
      index,
      action,
      stateBefore,
      stateAfter: result.state,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
    };
    trace.push(step);
    const messages = model.invariants({
      stateBefore,
      stateAfter: result.state,
      action,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
      trace,
    });
    state = result.state;
    if (messages.length > 0) {
      return {
        ok: false,
        seed,
        steps: trace,
        violation: violationOf(model.name, index, action, stateBefore, result.state, result.observed, expected, messages),
      };
    }
  }
  return { ok: true, seed, steps: trace };
}

/** Async counterpart of {@link runMbt} for browser-driven models. */
export async function runMbtAsync<State, Action, Observed>(
  model: AsyncMbtModel<State, Action, Observed>,
  seed: number,
  options: MbtRunOptions,
): Promise<MbtRunResult<State, Action, Observed>> {
  const rng = createPrng(seed);
  const limit = assertSteps(options.steps);
  let state: State = (await model.initial()) as State;
  const trace: MbtTraceStep<State, Action, Observed>[] = [];
  for (let index = 0; index < limit; index++) {
    const choices = await model.actions(state, rng, index);
    if (choices.length === 0) break;
    const action = rng.pick(choices);
    const stateBefore = state;
    const result = await model.step(stateBefore, action);
    const expected = model.reference ? await model.reference(stateBefore, action) : undefined;
    const step: MbtTraceStep<State, Action, Observed> = {
      index,
      action,
      stateBefore,
      stateAfter: result.state,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
    };
    trace.push(step);
    const messages = await model.invariants({
      stateBefore,
      stateAfter: result.state,
      action,
      observed: result.observed,
      ...(expected === undefined ? {} : { expected }),
      trace,
    });
    state = result.state;
    if (messages.length > 0) {
      return {
        ok: false,
        seed,
        steps: trace,
        violation: violationOf(model.name, index, action, stateBefore, result.state, result.observed, expected, messages),
      };
    }
  }
  return { ok: true, seed, steps: trace };
}

interface DdminResult<Action> {
  minimized: Action[];
  attempts: number;
}

function ddmin<Action>(actions: readonly Action[], fails: (candidate: readonly Action[]) => boolean): DdminResult<Action> {
  let current = [...actions];
  let attempts = 0;
  if (current.length === 0) return { minimized: current, attempts };
  if (!fails(current)) return { minimized: current, attempts: 0 };
  let granularity = 2;
  while (current.length >= 2) {
    const chunkSize = Math.ceil(current.length / granularity);
    const chunks: Action[][] = [];
    for (let start = 0; start < current.length; start += chunkSize) chunks.push(current.slice(start, start + chunkSize));
    let reduced = false;
    for (let i = 0; i < chunks.length; i++) {
      const candidate = [...chunks.slice(0, i).flat(), ...chunks.slice(i + 1).flat()];
      if (candidate.length === 0 || candidate.length === current.length) continue;
      attempts++;
      if (fails(candidate)) {
        current = candidate;
        granularity = Math.max(granularity - 1, 2);
        reduced = true;
        break;
      }
    }
    if (!reduced && chunks.length > 1) {
      for (const chunk of chunks) {
        if (chunk.length === 0 || chunk.length === current.length) continue;
        attempts++;
        if (fails(chunk)) {
          current = chunk;
          granularity = 2;
          reduced = true;
          break;
        }
      }
    }
    if (!reduced) {
      if (granularity >= current.length) break;
      granularity = Math.min(current.length, granularity * 2);
    }
  }
  // Final single-element pass guarantees 1-minimality even if the chunk schedule stopped early.
  let changed = true;
  while (changed) {
    changed = false;
    for (let i = 0; i < current.length; i++) {
      const candidate = [...current.slice(0, i), ...current.slice(i + 1)];
      attempts++;
      if (fails(candidate)) {
        current = candidate;
        changed = true;
        break;
      }
    }
  }
  return { minimized: current, attempts };
}

function stableKey(value: unknown): string {
  if (value === null || typeof value !== "object") return JSON.stringify(value) ?? String(value);
  if (Array.isArray(value)) return `[${value.map(stableKey).join(",")}]`;
  const record = value as Record<string, unknown>;
  return `{${Object.keys(record)
    .sort()
    .map((key) => `${JSON.stringify(key)}:${stableKey(record[key])}`)
    .join(",")}}`;
}

export interface MbtShrinkOptions<Action> {
  /** Optional per-action payload shrinker; defaults to `model.shrinkAction`. */
  shrinkAction?: (action: Action) => readonly Action[];
}

export interface MbtShrinkResult<Action> {
  original: Action[];
  minimized: Action[];
  attempts: number;
  removed: number;
  payloadShrunk: number;
}

/** Reduce a failing action sequence to a deterministic 1-minimal failing sequence. */
export function minimizeCounterexample<State, Action, Observed>(
  model: MbtModel<State, Action, Observed>,
  actions: readonly Action[],
  options: MbtShrinkOptions<Action> = {},
): MbtShrinkResult<Action> {
  const original = [...actions];
  const fails = (candidate: readonly Action[]): boolean => !runSequence(model, candidate).ok;
  if (!fails(original)) throw new Error(`mbt: sequence does not fail ${model.name}; nothing to shrink`);
  const first = ddmin(original, fails);
  let minimized = first.minimized;
  let attempts = first.attempts;
  let payloadShrunk = 0;
  const shrinkAction = options.shrinkAction ?? model.shrinkAction;
  if (shrinkAction) {
    // Strict progress: only accept a candidate whose canonical sequence key has not been visited before. An identity
    // shrinker, a duplicate candidate or a cycle between two failing payloads therefore converges instead of looping.
    const visited = new Set<string>([stableKey(minimized)]);
    let changed = true;
    while (changed) {
      changed = false;
      for (let i = 0; i < minimized.length; i++) {
        const candidates = shrinkAction(minimized[i]!);
        for (const candidate of candidates) {
          const next = [...minimized];
          next[i] = candidate;
          const key = stableKey(next);
          if (visited.has(key)) continue;
          visited.add(key);
          attempts++;
          if (fails(next)) {
            minimized = next;
            payloadShrunk++;
            changed = true;
            break;
          }
        }
        if (changed) break;
      }
    }
    const again = ddmin(minimized, fails);
    minimized = again.minimized;
    attempts += again.attempts;
  }
  return {
    original,
    minimized,
    attempts,
    removed: original.length - minimized.length,
    payloadShrunk,
  };
}

/** True when `actions` fails and removing any single action makes it pass (1-minimal counterexample). */
export function isOneMinimalCounterexample<State, Action, Observed>(
  model: MbtModel<State, Action, Observed>,
  actions: readonly Action[],
): boolean {
  if (runSequence(model, actions).ok) return false;
  for (let i = 0; i < actions.length; i++) {
    const candidate = [...actions.slice(0, i), ...actions.slice(i + 1)];
    if (!runSequence(model, candidate).ok) return false;
  }
  return true;
}

export interface MbtCounterexampleExpected {
  outcome: string;
  violation?: string;
  mutation?: string;
  [key: string]: unknown;
}

export interface MbtCounterexample<Action> {
  schema_version: 1;
  fixture_id: string;
  domain: string;
  invariant: string;
  source_layer: string;
  seed: number;
  original_length: number;
  minimized_steps: Action[];
  expected: MbtCounterexampleExpected;
  description?: string;
}

const REQUIRED_FIELDS = [
  "schema_version",
  "fixture_id",
  "domain",
  "invariant",
  "source_layer",
  "seed",
  "original_length",
  "minimized_steps",
  "expected",
] as const;
const ALLOWED_FIELDS = new Set<string>([...REQUIRED_FIELDS, "description"]);

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Serialize a counterexample with a stable field order and trailing newline. */
export function serializeCounterexample<Action>(counterexample: MbtCounterexample<Action>): string {
  const ordered: Record<string, unknown> = {
    schema_version: counterexample.schema_version,
    fixture_id: counterexample.fixture_id,
    domain: counterexample.domain,
    invariant: counterexample.invariant,
    source_layer: counterexample.source_layer,
    seed: counterexample.seed,
    original_length: counterexample.original_length,
    minimized_steps: counterexample.minimized_steps,
    expected: counterexample.expected,
  };
  if (counterexample.description !== undefined) ordered.description = counterexample.description;
  return `${JSON.stringify(ordered, null, 2)}\n`;
}

/** Parse and validate a shared spec/fixtures counterexample JSON document. */
export function deserializeCounterexample<Action>(text: string): MbtCounterexample<Action> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (error) {
    throw new Error(`mbt: counterexample is not valid JSON: ${error instanceof Error ? error.message : String(error)}`);
  }
  if (!isRecord(parsed)) throw new Error("mbt: counterexample must be a JSON object");
  for (const field of REQUIRED_FIELDS) {
    if (!(field in parsed)) throw new Error(`mbt: counterexample is missing required field ${field}`);
  }
  for (const field of Object.keys(parsed)) {
    if (!ALLOWED_FIELDS.has(field)) throw new Error(`mbt: counterexample has unknown field ${field}`);
  }
  if (parsed.schema_version !== 1) throw new Error(`mbt: unsupported schema_version ${String(parsed.schema_version)}`);
  for (const field of ["fixture_id", "domain", "invariant", "source_layer"] as const) {
    if (typeof parsed[field] !== "string" || parsed[field].trim() === "") {
      throw new Error(`mbt: ${field} must be a non-empty string`);
    }
  }
  if (typeof parsed.seed !== "number" || !Number.isInteger(parsed.seed)) throw new Error("mbt: seed must be an integer");
  const originalLength = parsed.original_length;
  if (typeof originalLength !== "number" || !Number.isInteger(originalLength) || originalLength < 0) {
    throw new Error("mbt: original_length must be a non-negative integer");
  }
  if (!Array.isArray(parsed.minimized_steps) || parsed.minimized_steps.length === 0) {
    throw new Error("mbt: minimized_steps must be a non-empty array");
  }
  if (originalLength < parsed.minimized_steps.length) {
    throw new Error("mbt: original_length must be at least minimized_steps.length");
  }
  for (let index = 0; index < parsed.minimized_steps.length; index++) {
    const step = parsed.minimized_steps[index];
    if (!isRecord(step) || Object.keys(step).length === 0) {
      throw new Error(`mbt: minimized_steps[${index}] must be a non-empty object`);
    }
    // Shared counterexample fixtures name their action discriminator `action`; the U1 plan-permission fixtures use
    // `kind`. Both must be a non-empty string so malformed steps fail closed before replay.
    const actionName = "action" in step ? step.action : "kind" in step ? step.kind : undefined;
    if (typeof actionName !== "string" || actionName.trim() === "") {
      throw new Error(`mbt: minimized_steps[${index}] must have a non-empty string action`);
    }
  }
  if (!isRecord(parsed.expected) || typeof parsed.expected.outcome !== "string" || parsed.expected.outcome.trim() === "") {
    throw new Error("mbt: expected.outcome must be a non-empty string");
  }
  if (parsed.description !== undefined && typeof parsed.description !== "string") {
    throw new Error("mbt: description must be a string when present");
  }
  return {
    schema_version: 1,
    fixture_id: parsed.fixture_id as string,
    domain: parsed.domain as string,
    invariant: parsed.invariant as string,
    source_layer: parsed.source_layer as string,
    seed: parsed.seed,
    original_length: originalLength,
    minimized_steps: parsed.minimized_steps as Action[],
    expected: parsed.expected as MbtCounterexampleExpected,
    ...(parsed.description === undefined ? {} : { description: parsed.description as string }),
  };
}
