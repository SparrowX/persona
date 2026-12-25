import { readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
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
} from "../test/mbt-engine";

const FIXTURE_DIR = fileURLToPath(new URL("../../../spec/fixtures/counterexamples/", import.meta.url));

interface PreviewRow {
  requested: string;
  effective: string;
  source: string;
  reason: string;
  unverified_cause?: string;
  owner_confirmable?: boolean;
  revision: string;
  allowed_modes?: string[];
  machine: string;
  workspace: string;
  launcher: string;
  host?: string;
  agent: string;
  role_id?: string;
  role?: string;
  model?: string;
}

type PlanPermissionStep =
  | { kind: "preview"; rows: PreviewRow[]; ready_count: number; blocked_count: number }
  | { kind: "confirm"; index: number }
  | { kind: "server_refresh"; rows: PreviewRow[]; ready_count: number; blocked_count: number }
  | { kind: "start" };

type PlanPermissionFixture = MbtCounterexample<PlanPermissionStep>;

interface MutationState {
  displayed: PreviewRow[] | null;
  fresh: PreviewRow[] | null;
  confirmed: number[];
}

interface MutationObserved {
  kind: PlanPermissionStep["kind"];
  outcome: "ok" | "violation";
}

// Canonical security fields compared by permconfirm.samePreviewSlice in
// server/internal/assistant/task/permconfirm/policy.go. samePreviewSlice normalizes the server's derived
// owner_confirmable and unverified_cause legacy notes away and treats empty allowed_modes as nil; every other
// TaskPermissionPreview wire field is compared by value. The one conditional exception is source: when ownerConfirms
// holds for the submitted and fresh row, samePreviewSlice copies the fresh source over the submitted one.
interface CanonicalRow {
  requested: string;
  effective: string;
  source: string;
  reason: string;
  revision: string;
  allowed_modes: string[];
  machine: string;
  role_id: string;
  role: string;
  workspace: string;
  launcher: string;
  host: string;
  agent: string;
  model: string;
}

function canonicalRow(row: PreviewRow): CanonicalRow {
  return {
    requested: row.requested ?? "",
    effective: row.effective ?? "",
    source: row.source ?? "",
    reason: row.reason ?? "",
    revision: row.revision ?? "",
    allowed_modes: [...(row.allowed_modes ?? [])],
    machine: row.machine ?? "",
    role_id: row.role_id ?? "",
    role: row.role ?? "",
    workspace: row.workspace ?? "",
    launcher: row.launcher ?? "",
    host: row.host ?? "",
    agent: row.agent ?? "",
    model: row.model ?? "",
  };
}

// windowsRoot mirrors server/internal/proto/nodepath.go: a drive path (C:\... or C:/...) needs a letter drive and
// a root separator, and a share path (\\server\share\...) needs non-empty server and share segments, neither "."
// nor "..".
function windowsRoot(p: string): boolean {
  if (p.length >= 3 && p[1] === ":" && (p[2] === "\\" || p[2] === "/")) {
    const code = p.charCodeAt(0) | 0x20;
    return code >= 0x61 && code <= 0x7a;
  }
  if (!p.startsWith("\\\\")) return false;
  const tail = p.slice(2);
  const sep = tail.search(/[\\/]/);
  if (sep <= 0) return false;
  const server = tail.slice(0, sep);
  if (server === "." || server === "..") return false;
  const afterServer = tail.slice(sep + 1);
  const shareEnd = afterServer.search(/[\\/]/);
  const share = shareEnd >= 0 ? afterServer.slice(0, shareEnd) : afterServer;
  return share !== "" && share !== "." && share !== "..";
}

// nodeAbs mirrors proto.NodeAbs in server/internal/proto/nodepath.go: an absolute directory on the node that
// reported it, in POSIX syntax (/...) or Windows syntax (a drive or a complete share).
function nodeAbs(p: string): boolean {
  return p.startsWith("/") || windowsRoot(p);
}

// OwnerConfirmable in server/internal/assistant/task/permconfirm/owner_confirm.go: a fresh row whose unverified
// cause is only the unknown agent behind a resolved target may be started on the owner's confirmation.
function isOwnerConfirmable(row: PreviewRow): boolean {
  return (
    row.reason === "unverified" &&
    row.unverified_cause === "agent_unknown" &&
    Boolean(row.requested) &&
    row.requested !== "plan" &&
    Boolean(row.machine) &&
    Boolean(row.launcher) &&
    Boolean(row.agent) &&
    Boolean(row.host) &&
    nodeAbs(row.workspace ?? "")
  );
}

// ownerConfirms in server/internal/assistant/task/permconfirm/owner_confirm.go: the submitted row carries the
// owner's kept confirmation of a fresh row that is still owner-confirmable at the same revision.
function ownerConfirms(submitted: PreviewRow, fresh: PreviewRow): boolean {
  const sub = canonicalRow(submitted);
  return (
    sub.source === "owner_confirmed" &&
    isOwnerConfirmable(fresh) &&
    sub.revision === canonicalRow(fresh).revision
  );
}

function rowDiffers(submitted: PreviewRow, fresh: PreviewRow): boolean {
  const left = canonicalRow(submitted);
  const right = canonicalRow(fresh);
  if (ownerConfirms(submitted, fresh)) {
    left.source = right.source;
  }
  return JSON.stringify(left) !== JSON.stringify(right);
}

type U1FailureClass = "stale_revision" | "unconfirmable_row" | "missing_revision";

const U1_FAILURE_CLASSES: readonly U1FailureClass[] = ["stale_revision", "unconfirmable_row", "missing_revision"];

// Closed deterministic vocabulary for U1 row payloads. The provenance generator below reads only the recorded seed:
// the seed selects the failure class and the PRNG picks the row target values from this vocabulary. It never reads a
// committed fixture's preview, confirm, server_refresh or start payloads.
const U1_ROW_VOCABULARY = {
  requested: ["bypassPermissions", "acceptEdits"],
  allowed_modes: [[], ["default"]],
  machine: ["mac", "linux"],
  workspace: ["/project/a", "/project/b"],
  stale_revision: ["rev-2", "rev-5"],
  unconfirmable_cause: ["computer_offline", "target_unresolved"],
} as const;

interface GeneratedU1Actions {
  failureClass: U1FailureClass;
  preview: Extract<PlanPermissionStep, { kind: "preview" }>;
  confirm: Extract<PlanPermissionStep, { kind: "confirm" }>;
  refresh: Extract<PlanPermissionStep, { kind: "server_refresh" }>;
  start: Extract<PlanPermissionStep, { kind: "start" }>;
}

function generateU1Actions(seed: number): GeneratedU1Actions {
  if (!Number.isInteger(seed)) {
    throw new RangeError(`u1 provenance: seed must be an integer, got ${String(seed)}`);
  }
  const classIndex = ((seed % U1_FAILURE_CLASSES.length) + U1_FAILURE_CLASSES.length) % U1_FAILURE_CLASSES.length;
  const failureClass = U1_FAILURE_CLASSES[classIndex]!;
  const rng = createPrng(seed);
  const base: PreviewRow = {
    requested: rng.pick(U1_ROW_VOCABULARY.requested),
    effective: "",
    source: "launcher",
    reason: "unverified",
    unverified_cause: "agent_unknown",
    owner_confirmable: true,
    revision: "rev-1",
    allowed_modes: [...rng.pick(U1_ROW_VOCABULARY.allowed_modes)],
    machine: rng.pick(U1_ROW_VOCABULARY.machine),
    workspace: rng.pick(U1_ROW_VOCABULARY.workspace),
    launcher: "cc-wrap",
    host: "herdr",
    agent: "claude",
  };
  const refreshed: PreviewRow = { ...base, allowed_modes: [...(base.allowed_modes ?? [])] };
  switch (failureClass) {
    case "stale_revision":
      refreshed.revision = rng.pick(U1_ROW_VOCABULARY.stale_revision);
      break;
    case "missing_revision":
      refreshed.revision = "";
      break;
    case "unconfirmable_row":
      refreshed.unverified_cause = rng.pick(U1_ROW_VOCABULARY.unconfirmable_cause);
      refreshed.owner_confirmable = false;
      break;
  }
  const previewRows = [base];
  const refreshRows = [refreshed];
  const counts = (rows: PreviewRow[]) => ({
    ready_count: rows.filter((row) => row.reason === "").length,
    blocked_count: rows.filter((row) => row.reason !== "").length,
  });
  return {
    failureClass,
    preview: { kind: "preview", rows: previewRows, ...counts(previewRows) },
    confirm: { kind: "confirm", index: 0 },
    refresh: { kind: "server_refresh", rows: refreshRows, ...counts(refreshRows) },
    start: { kind: "start" },
  };
}

// Deliberately buggy mutation: the model trusts a confirmation recorded on the displayed preview and applies it to
// the server's fresh preview even after the preview changed or stopped being owner-confirmable. The model receives
// only independently generated actions, never the fixture under test. The shared MBT engine must find and shrink this
// failure; the committed fixture records the resulting 1-minimal trace.
function buggyPlanPermissionModel(
  generated: GeneratedU1Actions,
): MbtModel<MutationState, PlanPermissionStep, MutationObserved> {
  const { preview, confirm, refresh, start } = generated;
  return {
    name: `u1-${generated.failureClass}`,
    initial: () => ({ displayed: null, fresh: null, confirmed: [] }),
    actions: (state) => {
      const options: PlanPermissionStep[] = [preview, confirm, start];
      if (state.confirmed.length > 0) options.push(refresh);
      return options;
    },
    step: (state, action) => {
      switch (action.kind) {
        case "preview":
          return {
            state: { displayed: action.rows, fresh: action.rows, confirmed: [] },
            observed: { kind: action.kind, outcome: "ok" },
          };
        case "confirm": {
          const row = state.displayed?.[action.index];
          const confirmed =
            row && row.reason === "unverified" && row.owner_confirmable === true
              ? [...new Set([...state.confirmed, action.index])]
              : state.confirmed;
          return { state: { ...state, confirmed }, observed: { kind: action.kind, outcome: "ok" } };
        }
        case "server_refresh":
          return { state: { ...state, fresh: action.rows }, observed: { kind: action.kind, outcome: "ok" } };
        case "start": {
          // A fresh row with an empty revision is not startable either (permconfirm.CheckStartPreconditions rejects
          // an empty revision), so keeping a confirmation across a missing revision is a violation just like a
          // changed revision.
          const applied =
            state.displayed && state.fresh
              ? state.confirmed.some((index) => {
                  const before = state.displayed![index];
                  const after = state.fresh![index];
                  return Boolean(
                    before &&
                      after &&
                      (rowDiffers(before, after) ||
                        !isOwnerConfirmable(after) ||
                        (after.revision ?? "") === ""),
                  );
                })
              : false;
          return { state, observed: { kind: action.kind, outcome: applied ? "violation" : "ok" } };
        }
      }
    },
    reference: (_state, action) => ({ kind: action.kind, outcome: "ok" }),
    invariants: ({ observed, expected }) =>
      observed.outcome === expected?.outcome
        ? []
        : [`stale confirmation applied to a changed fresh preview at ${observed.kind}`],
  };
}

function loadFixtures(): { file: string; fixture: PlanPermissionFixture }[] {
  return readdirSync(FIXTURE_DIR)
    .filter((name) => name.endsWith(".json"))
    .sort()
    .map((file) => ({
      file,
      fixture: deserializeCounterexample<PlanPermissionStep>(readFileSync(`${FIXTURE_DIR}${file}`, "utf8")),
    }));
}

function assertFixtureProvenance(file: string, fixture: PlanPermissionFixture): void {
  expect(fixture.schema_version, `${file}: schema_version`).toBe(1);
  expect(fixture.expected.outcome, `${file}: outcome`).toBe("refused");
  expect(fixture.expected.mutation, `${file}: mutation`).toBe("retain_confirmation_across_refresh");
  expect(fixture.original_length, `${file}: original_length`).toBeGreaterThan(fixture.minimized_steps.length);

  const generated = generateU1Actions(fixture.seed);
  const model = buggyPlanPermissionModel(generated);
  const first = runMbt(model, fixture.seed, { steps: fixture.original_length });
  const second = runMbt(model, fixture.seed, { steps: fixture.original_length });
  expect(first.ok, `${file}: first run must fail`).toBe(false);
  expect(second.ok, `${file}: second run must fail`).toBe(false);
  expect(first.steps.map((step) => step.action), `${file}: deterministic trace`).toEqual(
    second.steps.map((step) => step.action),
  );
  expect(first.steps.length, `${file}: original length`).toBe(fixture.original_length);
  expect(first.violation?.message, `${file}: violation message`).toContain("stale confirmation applied");

  const shrunk = minimizeCounterexample(
    model,
    first.steps.map((step) => step.action),
  );
  expect(shrunk.minimized, `${file}: independent generator must match committed minimized_steps`).toStrictEqual(
    fixture.minimized_steps,
  );
  expect(isOneMinimalCounterexample(model, fixture.minimized_steps), `${file}: 1-minimal`).toBe(true);
  for (let i = 0; i < fixture.minimized_steps.length; i++) {
    const withoutOne = [...fixture.minimized_steps.slice(0, i), ...fixture.minimized_steps.slice(i + 1)];
    expect(runSequence(model, withoutOne).ok, `${file}: removing step ${i} must pass`).toBe(true);
  }
}

const fixtures = loadFixtures();

describe("spec/fixtures/counterexamples provenance", () => {
  it("contains the plan-permissions fixtures", () => {
    expect(fixtures.length).toBeGreaterThanOrEqual(2);
    expect(fixtures.every(({ fixture }) => fixture.domain === "plan-permissions" && fixture.invariant === "U1")).toBe(true);
  });

  for (const { file, fixture } of fixtures) {
    it(`${file}: regenerates and shrinks to the committed 1-minimal steps from its seed`, () => {
      assertFixtureProvenance(file, fixture);
    });

    it(`${file}: round-trips through the deterministic serializer`, () => {
      const serialized = serializeCounterexample(fixture);
      expect(deserializeCounterexample<PlanPermissionStep>(serialized)).toEqual(fixture);
      expect(serializeCounterexample(deserializeCounterexample<PlanPermissionStep>(serialized))).toBe(serialized);
    });
  }

  it("fails closed when a committed fixture's row payload is mutated", () => {
    const mutations: [string, (row: PreviewRow) => void][] = [
      ["revision", (row) => { row.revision = "rev-tampered"; }],
      ["effective", (row) => { row.effective = "default"; }],
      ["allowed_modes", (row) => { row.allowed_modes = ["tampered-mode"]; }],
      ["status (reason)", (row) => { row.reason = "ready"; }],
      ["owner_confirmable", (row) => { row.owner_confirmable = !row.owner_confirmable; }],
    ];
    for (const { file, fixture } of fixtures) {
      const generated = generateU1Actions(fixture.seed);
      const model = buggyPlanPermissionModel(generated);
      const first = runMbt(model, fixture.seed, { steps: fixture.original_length });
      const regenerated = minimizeCounterexample(
        model,
        first.steps.map((step) => step.action),
      ).minimized;
      expect(regenerated, `${file}: independent generator baseline`).toStrictEqual(fixture.minimized_steps);
      for (const [label, mutate] of mutations) {
        const tampered = structuredClone(fixture);
        for (const step of tampered.minimized_steps) {
          if (step.kind === "preview" || step.kind === "server_refresh") {
            for (const row of step.rows) mutate(row);
          }
        }
        const provenanceMismatch = new RegExp(
          `^${file.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}: independent generator must match committed minimized_steps: expected `,
        );
        expect(tampered.minimized_steps, `${file}: ${label} must change`).not.toStrictEqual(fixture.minimized_steps);
        expect(regenerated, `${file}: ${label} independent generator ignores the tampered payload`).not.toStrictEqual(
          tampered.minimized_steps,
        );
        expect(
          () => assertFixtureProvenance(file, tampered),
          `${file}: ${label} mutating the committed payload must fail the provenance assertion`,
        ).toThrowError(provenanceMismatch);
      }
    }
  });
});

describe("U1 preview drift comparison", () => {
  const base: PreviewRow = {
    requested: "bypassPermissions",
    effective: "",
    source: "launcher",
    reason: "unverified",
    unverified_cause: "agent_unknown",
    owner_confirmable: true,
    revision: "rev-1",
    allowed_modes: [],
    machine: "mac",
    workspace: "/project/a",
    launcher: "cc-wrap",
    host: "herdr",
    agent: "claude",
  };

  it.each<[string, PreviewRow]>([
    ["allowed_modes", { ...base, allowed_modes: ["default"] }],
    ["effective", { ...base, effective: "default" }],
    ["source", { ...base, source: "default" }],
    ["requested", { ...base, requested: "default" }],
    ["reason", { ...base, reason: "blocked_dependency" }],
    ["machine", { ...base, machine: "linux" }],
    ["role_id", { ...base, role_id: "role-1" }],
    ["role", { ...base, role: "Role One" }],
    ["workspace", { ...base, workspace: "/project/b" }],
    ["launcher", { ...base, launcher: "claude" }],
    ["host", { ...base, host: "other-host" }],
    ["agent", { ...base, agent: "codex" }],
    ["model", { ...base, model: "model-x" }],
  ])("detects %s drift while revision stays unchanged", (_field, changed) => {
    expect(changed.revision).toBe(base.revision);
    expect(rowDiffers(base, changed)).toBe(true);
    expect(rowDiffers(changed, base)).toBe(true);
  });

  it("detects revision drift", () => {
    expect(rowDiffers(base, { ...base, revision: "rev-2" })).toBe(true);
  });

  it("compares canonical rows with omitted optional fields and empty modes", () => {
    const minimal: PreviewRow = {
      requested: "bypassPermissions",
      effective: "",
      source: "launcher",
      reason: "unverified",
      revision: "rev-1",
      machine: "mac",
      workspace: "/project/a",
      launcher: "cc-wrap",
      agent: "claude",
    };
    const expanded: PreviewRow = {
      ...minimal,
      allowed_modes: [],
      host: "",
      role_id: "",
      role: "",
      model: "",
    };
    expect(rowDiffers(minimal, expanded)).toBe(false);
  });

  it("normalizes the derived legacy notes and checks owner confirmability separately", () => {
    const notConfirmable: PreviewRow = {
      ...base,
      unverified_cause: "computer_offline",
      owner_confirmable: false,
    };
    expect(rowDiffers(base, notConfirmable)).toBe(false);
    expect(isOwnerConfirmable(base)).toBe(true);
    expect(isOwnerConfirmable(notConfirmable)).toBe(false);
  });

  it("normalizes owner_confirmed source only when ownerConfirms holds", () => {
    const submitted: PreviewRow = { ...base, source: "owner_confirmed" };
    const fresh: PreviewRow = { ...base, source: "launcher" };
    expect(submitted.revision).toBe(fresh.revision);
    expect(ownerConfirms(submitted, fresh)).toBe(true);
    expect(rowDiffers(submitted, fresh)).toBe(false);
  });

  it.each<[string, PreviewRow, PreviewRow]>([
    ["reverse direction", base, { ...base, source: "owner_confirmed" }],
    [
      "non-owner-confirmable fresh row with another reason",
      { ...base, source: "owner_confirmed", reason: "blocked_dependency" },
      { ...base, source: "launcher", reason: "blocked_dependency" },
    ],
    [
      "non-owner-confirmable fresh row requesting plan",
      { ...base, source: "owner_confirmed", requested: "plan" },
      { ...base, source: "launcher", requested: "plan" },
    ],
    [
      "non-owner-confirmable fresh row with a relative workspace",
      { ...base, source: "owner_confirmed", workspace: "project/a" },
      { ...base, source: "launcher", workspace: "project/a" },
    ],
    [
      "mismatched revision",
      { ...base, source: "owner_confirmed", revision: "rev-1" },
      { ...base, source: "launcher", revision: "rev-2" },
    ],
    ["unrelated source change", { ...base, source: "launcher" }, { ...base, source: "default" }],
  ])("detects source drift for %s", (_label, submitted, fresh) => {
    expect(ownerConfirms(submitted, fresh)).toBe(false);
    expect(rowDiffers(submitted, fresh)).toBe(true);
  });

  it.each<[string, string]>([
    ["POSIX absolute", "/project/a"],
    ["Windows drive with backslash", "C:\\project\\a"],
    ["Windows drive with slash", "C:/project/a"],
    ["UNC share", "\\\\server\\share"],
    ["UNC share with trailing separator", "\\\\server\\share\\"],
    ["UNC share directory", "\\\\server\\share\\dir"],
    ["UNC share with repeated separator below root", "\\\\server\\share\\\\me"],
    ["UNC share with forward slash", "\\\\server/share"],
    ["UNC share directory with forward slash", "\\\\server/share/dir"],
  ])("accepts %s workspace as absolute", (_label, workspace) => {
    const row: PreviewRow = { ...base, workspace };
    expect(nodeAbs(workspace)).toBe(true);
    expect(isOwnerConfirmable(row)).toBe(true);
    expect(ownerConfirms({ ...row, source: "owner_confirmed" }, row)).toBe(true);
  });

  it.each<[string, string]>([
    ["relative workspace", "project/a"],
    ["empty workspace", ""],
    ["bare drive", "C:"],
    ["drive-relative path", "C:project"],
    ["non-letter drive", "1:\\project"],
    ["UNC prefix only", "\\\\"],
    ["UNC prefix with third separator", "\\\\\\"],
    ["UNC leading extra separator", "\\\\\\share\\x"],
    ["incomplete UNC server", "\\\\server"],
    ["incomplete UNC share", "\\\\server\\"],
    ["UNC share empty after repeated separator", "\\\\server\\\\"],
    ["UNC repeated separator before share", "\\\\server\\\\share"],
    ["UNC repeated forward separators before share", "\\\\server//share"],
    ["UNC mixed separators before share", "\\\\server\\/share"],
    ["UNC repeated separator before share directory", "\\\\server\\\\sub\\dir"],
    ["UNC dot server", "\\\\.\\share"],
    ["UNC dotdot server", "\\\\..\\share"],
    ["UNC dot share", "\\\\server\\."],
    ["UNC dotdot share", "\\\\server\\.."],
    ["UNC dot share with rest", "\\\\server\\.\\x"],
    ["UNC dotdot share with rest", "\\\\server\\..\\other"],
  ])("rejects %s workspace as not absolute", (_label, workspace) => {
    const row: PreviewRow = { ...base, workspace };
    expect(nodeAbs(workspace)).toBe(false);
    expect(isOwnerConfirmable(row)).toBe(false);
    expect(ownerConfirms({ ...row, source: "owner_confirmed" }, row)).toBe(false);
  });

  it("flags an empty revision without any other drift in the buggy mutation model", () => {
    const actionsFor = (row: PreviewRow): GeneratedU1Actions => ({
      failureClass: "missing_revision",
      preview: { kind: "preview", rows: [{ ...row }], ready_count: 0, blocked_count: 1 },
      confirm: { kind: "confirm", index: 0 },
      refresh: { kind: "server_refresh", rows: [{ ...row }], ready_count: 0, blocked_count: 1 },
      start: { kind: "start" },
    });
    const sequenceFor = (actions: GeneratedU1Actions): PlanPermissionStep[] => [
      actions.preview,
      actions.confirm,
      actions.refresh,
      actions.start,
    ];
    const empty = actionsFor({ ...base, revision: "" });
    const emptyRun = runSequence(buggyPlanPermissionModel(empty), sequenceFor(empty));
    expect(emptyRun.ok).toBe(false);
    expect(emptyRun.violation?.message).toContain("stale confirmation applied");
    const kept = actionsFor(base);
    expect(runSequence(buggyPlanPermissionModel(kept), sequenceFor(kept)).ok).toBe(true);
  });
});
