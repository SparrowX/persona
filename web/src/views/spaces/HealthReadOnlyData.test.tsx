// @vitest-environment jsdom
// Retained panel contracts for HealthReadOnlyData (#41609):
// - permanent Health read-only history browsing (intake/strength/samples), pagination, and NDJSON export
// - strict read-only default vs explicit two-step delete confirmation for reports & Health memory
// - Manager-isolation fencing: generation guards against late responses, mid-switch reset,
//   hello reconnect recovery, and settled default-manager switch reset/fencing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { resetManagerChoice, setRosterDefault, settleRosterDefault } from "../../lib/manager-choice";
import type { HealthReport } from "../../lib/health-reports";
import { Toasts } from "../../ui/atoms";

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

const mockHub = vi.hoisted(() => ({
  listeners: new Map<string, Set<() => void>>(),
  apiHandler: null as ((path: string, init?: { method?: string; signal?: AbortSignal }) => Promise<unknown>) | null,
  blobHandler: null as ((path: string, init?: { onResponse?: (h: Headers, status: number) => void }) => Promise<Blob>) | null,
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: async (path: string, init: { method?: string; signal?: AbortSignal } = {}) => {
      if (mockHub.apiHandler) return mockHub.apiHandler(path, init);
      return {};
    },
    apiBlob: async (path: string, init: { onResponse?: (h: Headers, status: number) => void } = {}) => {
      if (mockHub.blobHandler) return mockHub.blobHandler(path, init);
      init.onResponse?.(new Headers({ "Content-Disposition": 'attachment; filename="health-intake-history.ndjson"' }), 200);
      return new Blob(['{"seq":1}\n'], { type: "application/x-ndjson" });
    },
  };
});

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    onHubEvent: (type: string, l: () => void) => {
      const set = mockHub.listeners.get(type) ?? new Set<() => void>();
      set.add(l);
      mockHub.listeners.set(type, set);
      return () => void set.delete(l);
    },
  };
});

import { HealthReadOnlyData } from "./HealthReadOnlyData";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const emitHello = async () => {
  await act(async () => {
    mockHub.listeners.get("hello")?.forEach((l) => l());
  });
  await flush();
};

beforeEach(() => {
  resetManagerChoice();
  mockHub.listeners.clear();
  mockHub.apiHandler = null;
  mockHub.blobHandler = null;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  resetManagerChoice();
  vi.restoreAllMocks();
});

describe("HealthReadOnlyData permanent history browsing, pagination, and export", () => {
  it("browses intake, strength, and samples pages, paginates with cursor, and exports NDJSON", async () => {
    const calls: string[] = [];
    const blobCalls: string[] = [];

    mockHub.apiHandler = async (path) => {
      calls.push(path);
      if (path.startsWith("/assistant/health/history/intake")) {
        if (path.includes("after=2")) {
          return {
            changes: [
              { id: "i3", kind: "protein", amount: 35, at: "2026-12-20T12:00:00Z", note: "Lunch", seq: 3, created_at: "2026-12-20T12:00:00Z" },
            ],
            next: "3",
            has_more: false,
          };
        }
        return {
          changes: [
            { id: "i1", kind: "water", amount: 300, at: "2026-12-20T08:00:00Z", note: "Morning glass", seq: 1, created_at: "2026-12-20T08:00:00Z" },
            { id: "i2", kind: "water", amount: 250, at: "2026-12-20T09:00:00Z", note: "", seq: 2, created_at: "2026-12-20T09:00:00Z", deleted_at: "2026-12-20T09:05:00Z" },
          ],
          next: "2",
          has_more: true,
        };
      }
      if (path.startsWith("/assistant/health/history/strength")) {
        return {
          changes: [
            { id: "s1", exercise: "squat", exercise_name: "Back Squat", weight: 80, reps: 5, warmup: false, at: "2026-12-20T18:00:00Z", seq: 10, created_at: "2026-12-20T18:00:00Z" },
          ],
          next: "10",
          has_more: false,
        };
      }
      if (path.startsWith("/assistant/health/history/samples")) {
        return {
          changes: [
            { seq: 20, op: "upsert", uuid: "u-hr-1", revision: 1, type: "heart_rate", value: 64, unit: "bpm", source_bundle_id: "com.apple.health", source_name: "Apple Watch", source_version: "1", generation: 1, start: "2026-12-20T07:00:00Z" },
          ],
          next: "20",
          has_more: false,
          high_water: "20",
        };
      }
      return {};
    };

    mockHub.blobHandler = async (path, init) => {
      blobCalls.push(path);
      init?.onResponse?.(new Headers({ "Content-Disposition": 'attachment; filename="health-samples-history.ndjson"' }), 200);
      return new Blob(['{"seq":20}\n'], { type: "application/x-ndjson" });
    };

    const prevCreate = URL.createObjectURL;
    const prevRevoke = URL.revokeObjectURL;
    URL.createObjectURL = vi.fn(() => "blob:test-export");
    URL.revokeObjectURL = vi.fn();
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    try {
      act(() => root.render(<><HealthReadOnlyData mid="mac-a" /><Toasts /></>));
      await flush();

      const section = () => host.querySelector('[data-testid="health-readonly-history"]')!;
      expect(section().textContent).toContain("Morning glass");
      expect(section().textContent).toContain("300");
      expect(section().textContent).toContain(t("spaces.history_removed"));

      // Paginate intake with Load more
      const loadMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-history-load-more"]')!;
      expect(loadMoreBtn).not.toBeNull();
      await act(async () => loadMoreBtn.click());
      await flush();
      expect(section().textContent).toContain("Lunch");
      expect(host.querySelector('[data-testid="health-history-load-more"]')).toBeNull();
      expect(calls.some((p) => p.includes("/assistant/health/history/intake?space=health&after=2&limit=50"))).toBe(true);

      // Switch to Strength tab
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-history-tab-strength"]')!.click());
      await flush();
      expect(section().textContent).toContain("Back Squat");
      expect(section().textContent).toContain("80");

      // Switch to Samples tab and export NDJSON
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-history-tab-samples"]')!.click());
      await flush();
      expect(section().textContent).toContain("Heart rate");
      expect(section().textContent).toContain("64 bpm");
      expect(section().textContent).toContain("Apple Watch");

      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-history-export"]')!.click());
      await flush();
      expect(blobCalls).toEqual(["/assistant/health/history/samples/export?space=health"]);
      expect(document.body.textContent).toContain("health-samples-history.ndjson");
    } finally {
      URL.createObjectURL = prevCreate;
      URL.revokeObjectURL = prevRevoke;
    }
  });
});

describe("HealthReadOnlyData delete confirmation boundary", () => {
  it("requires explicit two-step confirmation before deleting reports or Health memory when allowDelete is enabled", async () => {
    const deletes: string[] = [];
    let reports: HealthReport[] = [
      { name: "annual.pdf", title: "Annual Checkup", path: "/reports/annual.pdf", record_path: "/reports/annual.md", size: 1024, modified_at: "2026-12-01T00:00:00Z" },
    ];
    let memFiles = [
      { name: "sleep.md", content: "# Sleep\nWakes at 7am", updated_at: "2026-12-01T00:00:00Z" },
    ];

    mockHub.apiHandler = async (path, init) => {
      const method = init?.method ?? "GET";
      if (method === "DELETE") {
        deletes.push(path);
        if (path.includes("/health/reports/")) reports = [];
        if (path.includes("/assistant/memory/")) memFiles = [];
        return {};
      }
      if (path.endsWith("/health/reports")) return { reports };
      if (path.startsWith("/machines/mac-a/file")) return { text: "Summary body" };
      if (path.startsWith("/assistant/memory?space=health")) return { files: memFiles };
      return {};
    };

    act(() => root.render(<><HealthReadOnlyData mid="mac-a" allowDelete /><Toasts /></>));
    await flush();

    // 1. Report delete confirmation: Delete -> Keep (no DELETE sent) -> Delete -> Confirm (DELETE sent)
    const reportRow = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Annual Checkup"))!;
    await act(async () => reportRow.click());
    await flush();

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete"]')!.click());
    await flush();
    expect(deletes).toEqual([]);
    expect(document.body.textContent).toContain(t("spaces.report_delete_body"));

    const keepReportBtn = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("spaces.report_keep"))!;
    await act(async () => keepReportBtn.click());
    await flush();
    expect(deletes).toEqual([]);

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete"]')!.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete-confirm"]')!.click());
    await flush();
    expect(deletes).toEqual(["/machines/mac-a/health/reports/annual.pdf"]);
    expect(host.querySelector('[data-testid="health-readonly-reports"]')?.textContent).toContain(t("spaces.reports_empty"));

    // 2. Memory delete confirmation: Delete -> Keep (no DELETE sent) -> Delete -> Confirm (DELETE sent)
    const memRow = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("sleep"))!;
    await act(async () => memRow.click());
    await flush();

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete"]')!.click());
    await flush();
    expect(deletes).toEqual(["/machines/mac-a/health/reports/annual.pdf"]);
    expect(document.body.textContent).toContain(t("spaces.memory_delete_body"));

    const keepMemBtn = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("spaces.memory_keep"))!;
    await act(async () => keepMemBtn.click());
    await flush();
    expect(deletes).toEqual(["/machines/mac-a/health/reports/annual.pdf"]);

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete"]')!.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete-confirm"]')!.click());
    await flush();
    expect(deletes).toEqual([
      "/machines/mac-a/health/reports/annual.pdf",
      "/assistant/memory/sleep.md?space=health",
    ]);
    expect(host.querySelector('[data-testid="health-readonly-memory"]')?.textContent).toContain(t("spaces.memory_empty"));
  });
});

describe("HealthReadOnlyData Manager fencing, mid switch reset, and hello reconnect", () => {
  it("resets reports on mid change, drops late responses from previous machine, and shows unavailable when mid clears", async () => {
    const gateA = deferred<{ reports: HealthReport[] }>();
    mockHub.apiHandler = async (path) => {
      if (path.includes("/machines/mac-a/health/reports")) return gateA.promise;
      if (path.includes("/machines/mac-b/health/reports")) {
        return {
          reports: [{ name: "b.pdf", title: "Mac B Checkup", size: 256, modified_at: "2026-12-01T00:00:00Z" }],
        };
      }
      return {};
    };

    act(() => root.render(<HealthReadOnlyData mid="mac-a" />));
    await flush();

    // Switch to mac-b before mac-a answers.
    act(() => root.render(<HealthReadOnlyData mid="mac-b" />));
    await flush();
    const reportsCard = () => host.querySelector('[data-testid="health-readonly-reports"]')?.textContent ?? "";
    expect(reportsCard()).toContain("Mac B Checkup");

    // mac-a's late response must not overwrite mac-b's list.
    gateA.resolve({
      reports: [{ name: "a.pdf", title: "Mac A Stale", size: 64, modified_at: "2026-11-01T00:00:00Z" }],
    });
    await flush();
    expect(reportsCard()).toContain("Mac B Checkup");
    expect(reportsCard()).not.toContain("Mac A Stale");

    // Clearing mid must drop mac-b's reports immediately and surface unavailable.
    act(() => root.render(<HealthReadOnlyData mid={undefined} unavailable="manager unavailable" />));
    await flush();
    expect(reportsCard()).not.toContain("Mac B Checkup");
    expect(reportsCard()).toContain("manager unavailable");
  });

  it("reloads history, reports, and memory on hello reconnect after failures and reflects fresh data", async () => {
    let down = true;
    mockHub.apiHandler = async (path) => {
      if (down) throw new TypeError("Failed to fetch");
      if (path.startsWith("/assistant/health/history/intake")) {
        return {
          changes: [{ id: "i1", kind: "water", amount: 500, at: "2026-12-20T08:00:00Z", note: "Reconnected", seq: 1, created_at: "2026-12-20T08:00:00Z" }],
          next: "1",
          has_more: false,
        };
      }
      if (path.endsWith("/health/reports")) {
        return {
          reports: [{ name: "blood.pdf", title: "Blood test", size: 2048, modified_at: "2026-12-01T00:00:00Z" }],
        };
      }
      if (path.startsWith("/assistant/memory?space=health")) {
        return {
          files: [{ name: "allergy.md", content: "# Allergy\nNone", updated_at: "2026-12-01T00:00:00Z" }],
        };
      }
      return {};
    };

    const networkErr = errorText(new TypeError("Failed to fetch"));
    act(() => root.render(<HealthReadOnlyData mid="mac-a" />));
    await flush();
    expect(host.querySelector('[data-testid="health-readonly-history"]')?.textContent).toContain(networkErr);
    expect(host.querySelector('[data-testid="health-readonly-reports"]')?.textContent).toContain(networkErr);
    expect(host.querySelector('[data-testid="health-readonly-memory"]')?.textContent).toContain(networkErr);

    down = false;
    await emitHello();

    expect(host.querySelector('[data-testid="health-readonly-history"]')?.textContent).toContain("Reconnected");
    expect(host.querySelector('[data-testid="health-readonly-reports"]')?.textContent).toContain("Blood test");
    expect(host.querySelector('[data-testid="health-readonly-memory"]')?.textContent).toContain("allergy");
  });

  it("drops late tab/manager responses and resets all read-only panels on settled default-manager switch", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    let manager = "m1";
    const m1IntakeGate = deferred<{ changes: unknown[]; next: string; has_more: boolean }>();
    const m1MemGate = deferred<{ files: unknown[] }>();

    mockHub.apiHandler = async (path) => {
      if (path.startsWith("/assistant/health/history/intake")) {
        if (manager === "m1") return m1IntakeGate.promise;
        return {
          changes: [{ id: "m2-i", kind: "protein", amount: 40, at: "2026-12-20T12:00:00Z", note: "M2 Shake", seq: 1, created_at: "2026-12-20T12:00:00Z" }],
          next: "1",
          has_more: false,
        };
      }
      if (path.startsWith("/assistant/memory?space=health")) {
        if (manager === "m1") return m1MemGate.promise;
        return {
          files: [{ name: "m2-goal.md", content: "# M2 Goal\nRun 5k", updated_at: "2026-12-20T12:00:00Z" }],
        };
      }
      if (path.endsWith("/health/reports")) {
        return {
          reports: [{ name: `${manager}.pdf`, title: manager === "m1" ? "M1 Report" : "M2 Report", size: 128, modified_at: "2026-12-01T00:00:00Z" }],
        };
      }
      return {};
    };

    act(() => root.render(<HealthReadOnlyData mid="mac-a" />));
    await flush();
    expect(host.textContent).toContain("M1 Report");

    // Switch settled default manager to m2 while m1 intake & memory reads are still in flight.
    manager = "m2";
    act(() => setRosterDefault("m2"));
    await flush();

    expect(host.textContent).toContain("M2 Shake");
    expect(host.textContent).toContain("m2 goal");
    expect(host.textContent).toContain("M2 Report");
    expect(host.textContent).not.toContain("M1 Report");

    // Late m1 responses must be discarded and never overwrite m2.
    m1IntakeGate.resolve({
      changes: [{ id: "m1-i", kind: "water", amount: 999, at: "2026-12-20T08:00:00Z", note: "M1 Stale", seq: 1, created_at: "2026-12-20T08:00:00Z" }],
      next: "1",
      has_more: false,
    });
    m1MemGate.resolve({
      files: [{ name: "m1-stale.md", content: "# M1 Stale", updated_at: "2026-12-20T08:00:00Z" }],
    });
    await flush();

    expect(host.textContent).toContain("M2 Shake");
    expect(host.textContent).not.toContain("M1 Stale");
    expect(host.textContent).toContain("m2 goal");
    expect(host.textContent).not.toContain("m1 stale");
  });

  it("suppresses stale toast and reload when an in-flight delete settles after a settled default-manager switch", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    let manager = "m1";
    const deleteGate = deferred<unknown>();
    mockHub.apiHandler = async (path, init) => {
      if (init?.method === "DELETE") return deleteGate.promise;
      if (path.startsWith("/assistant/memory?space=health")) {
        return manager === "m1"
          ? { files: [{ name: "m1-note.md", content: "# M1 Note\nBody", updated_at: "2026-12-01T00:00:00Z" }] }
          : { files: [{ name: "m2-note.md", content: "# M2 Note\nBody", updated_at: "2026-12-01T00:00:00Z" }] };
      }
      return {};
    };

    const toasts = () => [...document.body.querySelectorAll<HTMLElement>("[aria-live] > div")];

    act(() => root.render(<><HealthReadOnlyData mid="mac-a" allowDelete /><Toasts /></>));
    await flush();

    const row = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("m1 note"))!;
    await act(async () => row.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete"]')!.click());
    await flush();

    const beforeToasts = toasts().length;
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete-confirm"]')!.click());
    await flush();

    // Switch default manager to m2 while m1's DELETE is still in flight.
    manager = "m2";
    act(() => setRosterDefault("m2"));
    await flush();
    expect(host.textContent).toContain("m2 note");

    // Late resolution of m1's DELETE must not fire a stale toast or overwrite m2's memory list.
    deleteGate.resolve({});
    await flush();
    expect(toasts().length).toBe(beforeToasts);
    expect(host.textContent).toContain("m2 note");
  });
});
