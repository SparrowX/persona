// @vitest-environment jsdom
// Permanent host-owned Health read-only history client contract (#38977, #41609):
// verifies all 6 routes (intake, strength, samples + /export), query normalization, NDJSON export
// filename/download handling, and default-manager isolation against manager-choice.ts.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import {
  downloadHealthHistoryExport,
  exportHealthHistory,
  healthHistoryExportPath,
  healthHistoryPath,
  readHealthIntakeHistory,
  readHealthSamplesHistory,
  readHealthStrengthHistory,
} from "./health-history";
import { chooseManager, resetManagerChoice, setRosterDefault } from "./manager-choice";

interface SeenRequest {
  method: string;
  url: string;
  manager: string | null;
}

const realFetch = globalThis.fetch;
let seen: SeenRequest[];
let responder: ((url: string, init?: RequestInit) => Response) | null;

beforeEach(() => {
  seen = [];
  responder = null;
  resetManagerChoice();
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const raw = String(input);
    const url = raw.replace(/^.*\/api\/v1/, "");
    const headers = new Headers(init?.headers);
    seen.push({
      method: init?.method ?? "GET",
      url,
      manager: headers.get("X-Persona-Manager"),
    });
    if (responder) return responder(url, init);
    return new Response(JSON.stringify({ changes: [], next: "0", has_more: false }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  }) as typeof fetch;
});

afterEach(() => {
  globalThis.fetch = realFetch;
  resetManagerChoice();
  vi.restoreAllMocks();
});

describe("health-history route & query construction", () => {
  it("builds all 6 permanent history and export routes with normalized query params", () => {
    expect(healthHistoryPath("intake")).toBe("/assistant/health/history/intake?space=health");
    expect(healthHistoryExportPath("intake")).toBe("/assistant/health/history/intake/export?space=health");
    expect(healthHistoryPath("strength", { after: "42", limit: 250 })).toBe(
      "/assistant/health/history/strength?space=health&after=42&limit=250",
    );
    expect(healthHistoryExportPath("strength", { after: 0, limit: 5000 })).toBe(
      "/assistant/health/history/strength/export?space=health&limit=1000",
    );
    expect(healthHistoryPath("samples", { after: 9, limit: 0, types: [" heart_rate ", "", "sleep_analysis"] })).toBe(
      "/assistant/health/history/samples?space=health&after=9&limit=1&types=heart_rate%2Csleep_analysis",
    );
    expect(healthHistoryExportPath("samples", { types: ["  "] })).toBe(
      "/assistant/health/history/samples/export?space=health",
    );
    // `types` is only emitted for the samples dataset.
    expect(healthHistoryPath("intake", { types: ["heart_rate"] })).toBe(
      "/assistant/health/history/intake?space=health",
    );
  });

  it("normalizes partial/empty JSON payloads safely for older hubs", async () => {
    responder = () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    const page = await readHealthIntakeHistory({ after: 12 });
    expect(page).toEqual({ changes: [], next: "12", has_more: false });
  });
});

describe("health-history default-manager isolation", () => {
  it("control: an assistant request without space= attaches the chosen manager header", async () => {
    chooseManager("m-1");
    seen.length = 0;
    await api("/assistant/health/history/intake");
    expect(seen.at(-1)?.manager).toBe("m-1");
  });

  it("isolates all 6 read and export routes to the default manager even when another manager is chosen", async () => {
    chooseManager("m-1");
    seen.length = 0;

    responder = (url) => {
      if (url.includes("/export")) {
        return new Response('{"seq":1}\n', {
          status: 200,
          headers: {
            "Content-Type": "application/x-ndjson; charset=utf-8",
            "Content-Disposition": 'attachment; filename="health-custom.ndjson"',
          },
        });
      }
      return new Response(JSON.stringify({ changes: [], next: "0", has_more: false }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    };

    await readHealthIntakeHistory({ limit: 20 });
    await readHealthStrengthHistory({ after: "5", limit: 20 });
    await readHealthSamplesHistory({ limit: 10, types: ["heart_rate"] });
    await exportHealthHistory("intake");
    await exportHealthHistory("strength");
    await exportHealthHistory("samples", { types: ["step_count"] });

    expect(seen.map((s) => `${s.method} ${s.url}`)).toEqual([
      "GET /assistant/health/history/intake?space=health&limit=20",
      "GET /assistant/health/history/strength?space=health&after=5&limit=20",
      "GET /assistant/health/history/samples?space=health&limit=10&types=heart_rate",
      "GET /assistant/health/history/intake/export?space=health",
      "GET /assistant/health/history/strength/export?space=health",
      "GET /assistant/health/history/samples/export?space=health&types=step_count",
    ]);
    expect(seen.map((s) => s.manager)).toEqual([null, null, null, null, null, null]);
  });

  it("supports an explicit manager override via itemHeaders and drops it once that manager becomes default", async () => {
    chooseManager("m-1");
    seen.length = 0;

    await readHealthIntakeHistory({ manager: "m-2" });
    expect(seen.at(-1)?.manager).toBe("m-2");

    setRosterDefault("m-2");
    seen.length = 0;
    await readHealthIntakeHistory({ manager: "m-2" });
    expect(seen.at(-1)?.manager).toBeNull();
  });
});

describe("health-history NDJSON export and download", () => {
  it("uses Content-Disposition filename when safe and falls back to dataset default when missing or unsafe", async () => {
    responder = (url) => {
      const disposition = url.includes("/intake/export")
        ? 'attachment; filename="health-intake-history.ndjson"'
        : 'attachment; filename="../escape.ndjson"';
      return new Response('{"seq":1}\n{"seq":2}\n', {
        status: 200,
        headers: {
          "Content-Type": "application/x-ndjson; charset=utf-8",
          "Content-Disposition": disposition,
        },
      });
    };

    const intake = await exportHealthHistory("intake");
    expect(intake.filename).toBe("health-intake-history.ndjson");
    expect(intake.blob.size).toBeGreaterThan(0);

    const strength = await exportHealthHistory("strength");
    expect(strength.filename).toBe("health-strength-history.ndjson");
  });

  it("downloads the exported blob through an object URL and revokes it", async () => {
    vi.useFakeTimers();
    responder = () =>
      new Response('{"seq":1}\n', {
        status: 200,
        headers: {
          "Content-Type": "application/x-ndjson; charset=utf-8",
          "Content-Disposition": 'attachment; filename="health-samples-history.ndjson"',
        },
      });

    const createURL = vi.fn(() => "blob:health-export");
    const revokeURL = vi.fn();
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const prevCreate = URL.createObjectURL;
    const prevRevoke = URL.revokeObjectURL;
    URL.createObjectURL = createURL;
    URL.revokeObjectURL = revokeURL;
    try {
      const name = await downloadHealthHistoryExport("samples");
      expect(name).toBe("health-samples-history.ndjson");
      expect(createURL).toHaveBeenCalledTimes(1);
      expect(clickSpy).toHaveBeenCalledTimes(1);
      vi.advanceTimersByTime(60_000);
      expect(revokeURL).toHaveBeenCalledWith("blob:health-export");
    } finally {
      URL.createObjectURL = prevCreate;
      URL.revokeObjectURL = prevRevoke;
      vi.useRealTimers();
    }
  });
});
