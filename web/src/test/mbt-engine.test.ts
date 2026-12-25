import { describe, expect, it } from "vitest";
import {
  createPrng,
  deserializeCounterexample,
  isOneMinimalCounterexample,
  minimizeCounterexample,
  runMbt,
  runSequence,
  serializeCounterexample,
  type MbtCounterexample,
  type MbtModel,
} from "./mbt-engine";

type SubsequenceAction = "alpha" | "beta" | "gamma" | "delta" | "epsilon";
interface SubsequenceState {
  history: SubsequenceAction[];
}
interface SubsequenceObserved {
  bad: boolean;
  length: number;
}

const ALPHABET: readonly SubsequenceAction[] = ["alpha", "beta", "gamma", "delta", "epsilon"];
const REQUIRED_ORDER: readonly SubsequenceAction[] = ["alpha", "beta", "gamma"];

function hasOrderedSubsequence(history: readonly SubsequenceAction[]): boolean {
  let matched = 0;
  for (const action of history) {
    if (matched < REQUIRED_ORDER.length && action === REQUIRED_ORDER[matched]) matched++;
  }
  return matched === REQUIRED_ORDER.length;
}

// Anti-vacuity model: the reference model says every sequence is fine, while the deliberately buggy SUT reports a
// violation once it sees alpha, beta, gamma in order. A correct MBT runner must fail deterministically, and the
// shrinker must reduce a long random failing trace to the 3-step minimal subsequence.
const buggySubsequenceModel: MbtModel<SubsequenceState, SubsequenceAction, SubsequenceObserved> = {
  name: "ordered-subsequence-bug",
  initial: () => ({ history: [] }),
  actions: () => ALPHABET,
  step: (state, action) => {
    const history = [...state.history, action];
    return { state: { history }, observed: { bad: hasOrderedSubsequence(history), length: history.length } };
  },
  reference: (state) => ({ bad: false, length: state.history.length + 1 }),
  invariants: ({ observed, expected }) =>
    observed.bad === expected?.bad
      ? []
      : [`buggy violation: ordered subsequence alpha,beta,gamma observed at step length ${observed.length}`],
};

describe("seeded PRNG", () => {
  it("is deterministic for an integer seed and different seeds diverge", () => {
    const a = createPrng(20261225);
    const b = createPrng(20261225);
    const c = createPrng(20261226);
    const seqA = Array.from({ length: 8 }, () => a.next());
    const seqB = Array.from({ length: 8 }, () => b.next());
    const seqC = Array.from({ length: 8 }, () => c.next());
    expect(seqA).toEqual(seqB);
    expect(seqA).not.toEqual(seqC);
    expect(seqA.every((value) => value >= 0 && value < 1)).toBe(true);
  });

  it("rejects non-integer seeds and invalid bounds", () => {
    expect(() => createPrng(1.5)).toThrow(/integer/);
    expect(() => createPrng(Number.NaN)).toThrow(/integer/);
    const rng = createPrng(7);
    expect(() => rng.int(0)).toThrow(/positive integer/);
    expect(() => rng.pick([])).toThrow(/non-empty/);
  });
});

describe("MBT runner and deterministic 1-minimal shrinker", () => {
  const SEED = 20261225;
  const STEPS = 40;

  it("fails deterministically on a fixed seed for a deliberately buggy model", () => {
    const first = runMbt(buggySubsequenceModel, SEED, { steps: STEPS });
    const second = runMbt(buggySubsequenceModel, SEED, { steps: STEPS });
    expect(first.ok).toBe(false);
    expect(second.ok).toBe(false);
    expect(first.steps.map((step) => step.action)).toEqual(second.steps.map((step) => step.action));
    expect(first.violation?.message).toBe(second.violation?.message);
    expect(first.violation?.message).toContain("ordered subsequence alpha,beta,gamma");
    expect(first.violation?.stepIndex).toBe(first.steps.length - 1);
    // The random trace is long enough to exercise the shrinker (>= 20 actions).
    expect(first.steps.length).toBeGreaterThanOrEqual(20);
  });

  it("shrinks a long random failing trace to a provably 1-minimal counterexample of at most 3 steps", () => {
    const failure = runMbt(buggySubsequenceModel, SEED, { steps: STEPS });
    expect(failure.ok).toBe(false);
    const original = failure.steps.map((step) => step.action);
    expect(original.length).toBeGreaterThanOrEqual(20);

    const shrunk = minimizeCounterexample(buggySubsequenceModel, original);
    expect(shrunk.minimized).toEqual(["alpha", "beta", "gamma"]);
    expect(shrunk.minimized.length).toBeLessThanOrEqual(3);
    expect(shrunk.removed).toBe(original.length - 3);
    expect(shrunk.attempts).toBeGreaterThan(0);
    expect(isOneMinimalCounterexample(buggySubsequenceModel, shrunk.minimized)).toBe(true);

    // Re-shrinking the minimized trace is a fixed point (deterministic).
    const again = minimizeCounterexample(buggySubsequenceModel, shrunk.minimized);
    expect(again.minimized).toEqual(shrunk.minimized);

    // Every single deletion passes; only the complete 3-step sequence fails.
    for (let i = 0; i < shrunk.minimized.length; i++) {
      const withoutOne = [...shrunk.minimized.slice(0, i), ...shrunk.minimized.slice(i + 1)];
      expect(runSequence(buggySubsequenceModel, withoutOne).ok).toBe(true);
    }
  });

  it("reproduces the exact violation when replaying a serialized JSON counterexample", () => {
    const failure = runMbt(buggySubsequenceModel, SEED, { steps: STEPS });
    const shrunk = minimizeCounterexample(
      buggySubsequenceModel,
      failure.steps.map((step) => step.action),
    );
    const minimizedViolation = runSequence(buggySubsequenceModel, shrunk.minimized).violation;
    expect(minimizedViolation?.stepIndex).toBe(2);
    const counterexample: MbtCounterexample<{ action: SubsequenceAction }> = {
      schema_version: 1,
      fixture_id: "engine-self-check-subsequence-bug",
      domain: "engine-self-check",
      invariant: "U1",
      source_layer: "web",
      seed: SEED,
      original_length: failure.steps.length,
      minimized_steps: shrunk.minimized.map((action) => ({ action })),
      expected: {
        outcome: "violation",
        violation: minimizedViolation?.message,
        mutation: "report-ordered-subsequence",
      },
    };
    const json = serializeCounterexample(counterexample);
    expect(json.endsWith("\n")).toBe(true);
    expect(Object.keys(JSON.parse(json) as Record<string, unknown>)).toEqual([
      "schema_version",
      "fixture_id",
      "domain",
      "invariant",
      "source_layer",
      "seed",
      "original_length",
      "minimized_steps",
      "expected",
    ]);

    const restored = deserializeCounterexample<{ action: SubsequenceAction }>(json);
    expect(restored).toEqual(counterexample);
    const replayed = runSequence(
      buggySubsequenceModel,
      restored.minimized_steps.map((step) => step.action),
    );
    expect(replayed.ok).toBe(false);
    expect(replayed.violation?.message).toBe(minimizedViolation?.message);
    expect(replayed.violation?.message).toBe(restored.expected.violation);
    expect(replayed.violation?.stepIndex).toBe(2);
    expect(replayed.steps.map((step) => step.action)).toEqual(["alpha", "beta", "gamma"]);
  });

  it("rejects malformed counterexample JSON", () => {
    expect(() => deserializeCounterexample("not json")).toThrow(/not valid JSON/);
    expect(() => deserializeCounterexample(JSON.stringify({ schema_version: 2 }))).toThrow(/missing required field/);
    const base = {
      schema_version: 1,
      fixture_id: "x",
      domain: "d",
      invariant: "U1",
      source_layer: "web",
      seed: 1,
      original_length: 2,
      minimized_steps: [{ action: "a" }],
      expected: { outcome: "violation" },
    };
    expect(deserializeCounterexample(JSON.stringify(base)).fixture_id).toBe("x");
    expect(deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{ kind: "preview" }] })).minimized_steps).toEqual([
      { kind: "preview" },
    ]);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, schema_version: 2 }))).toThrow(/schema_version/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, seed: 1.2 }))).toThrow(/seed/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, original_length: 0 }))).toThrow(/original_length/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, expected: {} }))).toThrow(/outcome/);
    // Unknown top-level fields fail closed, matching the Python fixture validator.
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, extra: true }))).toThrow(/unknown field extra/);
    // minimized_steps must be a non-empty array of non-empty objects with a non-empty string action.
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [] }))).toThrow(/non-empty array/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: ["alpha"] }))).toThrow(/non-empty object/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{}] }))).toThrow(/non-empty object/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{ foo: "bar" }] }))).toThrow(/action/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{ action: "" }] }))).toThrow(/action/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{ action: "  " }] }))).toThrow(/action/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{ action: 3 }] }))).toThrow(/action/);
    expect(() => deserializeCounterexample(JSON.stringify({ ...base, minimized_steps: [{ action: 3, kind: "preview" }] }))).toThrow(/action/);
  });
});

type PayloadAction = { kind: "noop" } | { kind: "set"; value: number };
interface PayloadState {
  last: number;
}
interface PayloadObserved {
  bad: boolean;
  last: number;
}

// A second anti-vacuity model: the bug depends on a numeric payload (value >= 10), so ddmin alone cannot minimize it;
// the optional per-action payload shrinker must find the boundary value 10.
const payloadBoundaryModel: MbtModel<PayloadState, PayloadAction, PayloadObserved> = {
  name: "payload-boundary-bug",
  initial: () => ({ last: 0 }),
  actions: () => [{ kind: "noop" }],
  step: (state, action) => {
    const last = action.kind === "set" ? action.value : state.last;
    return { state: { last }, observed: { bad: action.kind === "set" && action.value >= 10, last } };
  },
  reference: (state, action) => ({
    bad: false,
    last: action.kind === "set" ? action.value : state.last,
  }),
  invariants: ({ observed, expected }) =>
    observed.bad === expected?.bad ? [] : [`payload boundary violation: set ${observed.last}`],
  shrinkAction: (action) =>
    action.kind === "set"
      ? [
          { kind: "set", value: Math.floor(action.value / 2) },
          { kind: "set", value: action.value - 1 },
        ]
      : [],
};

describe("payload shrinking", () => {
  it("reduces a long failing sequence and its numeric payload to the boundary value", () => {
    const original: PayloadAction[] = [
      { kind: "noop" },
      { kind: "set", value: 50 },
      { kind: "noop" },
      { kind: "set", value: 30 },
      { kind: "noop" },
    ];
    const shrunk = minimizeCounterexample(payloadBoundaryModel, original);
    expect(shrunk.minimized).toEqual([{ kind: "set", value: 10 }]);
    expect(shrunk.payloadShrunk).toBeGreaterThan(0);
    expect(isOneMinimalCounterexample(payloadBoundaryModel, shrunk.minimized)).toBe(true);
    expect(runSequence(payloadBoundaryModel, [{ kind: "set", value: 9 }]).ok).toBe(true);
    expect(runSequence(payloadBoundaryModel, shrunk.minimized).ok).toBe(false);
  });

  it("terminates when shrinkAction returns the same action without progress", () => {
    const original: PayloadAction[] = [
      { kind: "set", value: 50 },
      { kind: "noop" },
    ];
    const shrunk = minimizeCounterexample(payloadBoundaryModel, original, {
      shrinkAction: (action): PayloadAction[] =>
        action.kind === "set" ? [{ kind: "set", value: action.value }] : [],
    });
    expect(shrunk.minimized).toEqual([{ kind: "set", value: 50 }]);
    expect(shrunk.payloadShrunk).toBe(0);
  });

  it("terminates when shrinkAction cycles between two failing payloads", () => {
    const original: PayloadAction[] = [
      { kind: "set", value: 50 },
      { kind: "noop" },
    ];
    const shrunk = minimizeCounterexample(payloadBoundaryModel, original, {
      shrinkAction: (action): PayloadAction[] => {
        if (action.kind !== "set") return [];
        return [{ kind: "set", value: action.value === 10 ? 11 : 10 }];
      },
    });
    expect(shrunk.minimized).toEqual([{ kind: "set", value: 11 }]);
    // 50 -> 10 -> 11; the next 11 -> 10 candidate is already visited and must be skipped.
    expect(shrunk.payloadShrunk).toBe(2);
    expect(shrunk.attempts).toBeLessThan(50);
  });
});
