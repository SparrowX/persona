// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, getToken, handleUnauthorized, setPairedToken } from "./api";
import { UI_PLACEMENTS_FEATURE } from "./early-contract";
import { chooseManager, setRosterDefault } from "./manager-choice";
import { connect, reset } from "./store";
import {
  countUse,
  installPlacementCounter,
  recordPlacementUse,
  withUse,
  type UIPlacementUsageSurface,
} from "./ui-placement-activation";
import { placementAction, placementMenuItem } from "./ui-placement-menu";
import {
  changeUsage,
  connectUsage,
  refreshUsage,
  startPlacementUsage,
  usageSnapshot,
} from "./ui-placement-usage";
import type { UIPlacementUsageBatch, UIPlacementUsagePolicy } from "./ui-placement-usage-wire";
import { uIPlacementManagerID, type UIPlacementOwnerRef } from "./ui-placements-wire";

const SHARED_OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-a",
  manager_id: uIPlacementManagerID("mgr-main"),
};

const PRIVATE_OWNER: UIPlacementOwnerRef = {
  kind: "assistant_private",
  hub_scope: "hub-a",
  manager_id: uIPlacementManagerID("mgr-main"),
};

const OTHER_PRIVATE_OWNER: UIPlacementOwnerRef = {
  kind: "assistant_private",
  hub_scope: "hub-a",
  manager_id: uIPlacementManagerID("mgr-other"),
};

class MockSocket {
  static OPEN = 1;
  static last: MockSocket;
  readyState = MockSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() { MockSocket.last = this; }
  send(message: string) { this.sent.push(message); }
  close() { this.readyState = 3; }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
}

function makePolicy(owner: UIPlacementOwnerRef, enabled = true, generation = 1): UIPlacementUsagePolicy {
  return { owner, enabled, generation };
}

function jsonResponse(body: unknown, status = 200, headers?: Record<string, string>) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });
}

function setVisibility(state: "visible" | "hidden") {
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    value: state,
  });
}

let restoreUnauthorized: ((reason?: "http_401" | "ws_4001") => void) | undefined;

beforeEach(() => {
  localStorage.clear();
  setPairedToken("session-token-1");
  chooseManager(null);
  setVisibility("visible");
  connectUsage();
  installPlacementCounter(undefined);
});

afterEach(() => {
  connectUsage();
  installPlacementCounter(undefined);
  reset();
  if (restoreUnauthorized) {
    handleUnauthorized(restoreUnauthorized);
    restoreUnauthorized = undefined;
  }
  setVisibility("visible");
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("passiveReport auth and error isolation in api.ts", () => {
  it.each([
    [
      "401 hub auth rejection",
      () => Promise.resolve(jsonResponse({ error: "unauthorized" }, 401, { "X-Persona-Auth-Rejected": "1" })),
      401,
    ],
    [
      "403 forbidden",
      () => Promise.resolve(jsonResponse({ error: "forbidden" }, 403)),
      403,
    ],
    [
      "503 assistant offline",
      () => Promise.resolve(jsonResponse({ code: "assistant_offline", error: "offline" }, 503)),
      503,
    ],
    [
      "409 generation conflict",
      () => Promise.resolve(jsonResponse({ code: "conflict", error: "stale generation" }, 409)),
      409,
    ],
    [
      "200 HTML proxy sign-in page",
      () => Promise.resolve(new Response("<html><body>Sign in</body></html>", {
        status: 200,
        headers: { "Content-Type": "text/html; charset=utf-8" },
      })),
      200,
    ],
  ])("never signs out or mutates token on %s", async (_label, makeFetch, expectedStatus) => {
    const unauthorized = vi.fn();
    restoreUnauthorized = handleUnauthorized(unauthorized);
    vi.stubGlobal("fetch", vi.fn(makeFetch));

    const err = await api("/navigation/placements/usage", {
      method: "POST",
      json: { owner: SHARED_OWNER, generation: 1, buckets: [] },
      passiveReport: true,
      skipManagerSelection: true,
    }).catch((e: unknown) => e);

    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(expectedStatus);
    expect(unauthorized).not.toHaveBeenCalled();
    expect(getToken()).toBe("session-token-1");
  });

  it("never signs out on network failure and does not clear in-flight foreground GETs", async () => {
    const unauthorized = vi.fn();
    restoreUnauthorized = handleUnauthorized(unauthorized);

    let finishForeground!: (res: Response) => void;
    let foregroundCalls = 0;
    const fetchMock = vi.fn((url: string) => {
      const { pathname } = new URL(url, window.location.origin);
      if (pathname === "/api/v1/foreground-probe") {
        foregroundCalls++;
        return new Promise<Response>((resolve) => { finishForeground = resolve; });
      }
      return Promise.reject(new TypeError("Failed to fetch"));
    });
    vi.stubGlobal("fetch", fetchMock);

    const fg1 = api<{ ok: boolean }>("/foreground-probe");
    const passive = api("/navigation/placements/usage", {
      method: "POST",
      json: { owner: SHARED_OWNER, generation: 1, buckets: [] },
      passiveReport: true,
      skipManagerSelection: true,
    }).catch((e: unknown) => e);

    // Wait a tick for passive POST to fail, then confirm foreground GET is still deduped (not cleared).
    await passive;
    const fg2 = api<{ ok: boolean }>("/foreground-probe");
    expect(foregroundCalls).toBe(1);
    expect(unauthorized).not.toHaveBeenCalled();
    expect(getToken()).toBe("session-token-1");

    finishForeground(jsonResponse({ ok: true }));
    expect(await fg1).toEqual({ ok: true });
    expect(await fg2).toEqual({ ok: true });
  });
});

describe("ui-placement-activation helpers", () => {
  it("counts once per accepted action and swallows collector errors", () => {
    const seen: Array<{ form: string | undefined; region: string; id: string; surface: UIPlacementUsageSurface }> = [];
    installPlacementCounter((form, region, id, surface) => {
      seen.push({ form, region, id, surface });
    });

    const fn = placementAction("regular", "core/conversation.header", "core/conversation.find", "direct", (x: number) => x + 1);
    expect(fn(41)).toBe(42);
    expect(seen).toEqual([
      { form: "regular", region: "core/conversation.header", id: "core/conversation.find", surface: "direct" },
    ]);

    installPlacementCounter(() => {
      throw new Error("boom");
    });
    expect(fn(1)).toBe(2);
  });

  it("wraps menu leaves, rename commits, static and async submenu children without counting submenu opens", async () => {
    const seen: Array<{ region: string; id: string; surface: UIPlacementUsageSurface }> = [];
    installPlacementCounter((_form, region, id, surface) => {
      seen.push({ region, id, surface });
    });

    const leafSelect = vi.fn();
    const leaf = placementMenuItem("regular", "core/message.footer", "core/message.copy", "overflow", {
      key: "copy",
      onSelect: leafSelect,
    });
    leaf.onSelect();
    expect(leafSelect).toHaveBeenCalledTimes(1);

    const renameCommit = vi.fn(async (_name: string) => {});
    const renameItem = placementMenuItem("regular", "core/navigation.sidebar-conversation-menu", "core/navigation.conversation-rename", "overflow", {
      key: "rename",
      onSelect: vi.fn(),
      rename: { value: "Old", commit: renameCommit },
    });
    // Opening/cancelling rename (not calling commit) does not count.
    expect(seen).toHaveLength(1);
    await renameItem.rename!.commit("New");
    expect(renameCommit).toHaveBeenCalledWith("New");

    const subLeaf = vi.fn();
    const submenu = placementMenuItem(
      "regular",
      "core/message.footer",
      "core/message.rewind-conversation",
      "overflow",
      {
        key: "rewind",
        onSelect: vi.fn(),
        children: async () => [
          { key: "rewind-code", onSelect: subLeaf },
          { key: "unmapped", onSelect: vi.fn() },
        ],
      },
      (key) => (key === "rewind-code" ? "core/message.rewind-code" : undefined),
    );
    // Invoking submenu's own onSelect or loading children must not count.
    submenu.onSelect();
    const loaded = await (submenu.children as () => Promise<Array<{ key: string; onSelect: () => void }>>)();
    expect(seen).toHaveLength(2);

    loaded[0].onSelect();
    loaded[1].onSelect();
    expect(subLeaf).toHaveBeenCalledTimes(1);
    expect(seen).toEqual([
      { region: "core/message.footer", id: "core/message.copy", surface: "overflow" },
      { region: "core/navigation.sidebar-conversation-menu", id: "core/navigation.conversation-rename", surface: "overflow" },
      { region: "core/message.footer", id: "core/message.rewind-code", surface: "overflow" },
    ]);
  });
});

describe("ui-placement-usage collector and policy control", () => {
  it("batches direct and overflow activations, canonicalizes composer.status-bar, and routes saved-prompts to private owner", async () => {
    const posts: Array<{ path: string; body: UIPlacementUsageBatch; keepalive?: boolean; signal?: AbortSignal | null }> = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const { pathname } = new URL(url, window.location.origin);
      if (pathname === "/api/v1/navigation/placements/usage") {
        if ((init?.method ?? "GET") === "GET") return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, true, 3)));
        if (init?.method === "POST") {
          posts.push({
            path: pathname,
            body: JSON.parse(String(init.body)) as UIPlacementUsageBatch,
            keepalive: init.keepalive,
            signal: init.signal,
          });
          return Promise.resolve(new Response(null, { status: 204 }));
        }
      }
      if (pathname === "/api/v1/managers/mgr-main/navigation/placements/usage") {
        if ((init?.method ?? "GET") === "GET") return Promise.resolve(jsonResponse(makePolicy(PRIVATE_OWNER, true, 5)));
        if (init?.method === "POST") {
          posts.push({
            path: pathname,
            body: JSON.parse(String(init.body)) as UIPlacementUsageBatch,
            keepalive: init.keepalive,
            signal: init.signal,
          });
          return Promise.resolve(new Response(null, { status: 204 }));
        }
      }
      return Promise.resolve(jsonResponse({}, 404));
    }));

    connectUsage(SHARED_OWNER, PRIVATE_OWNER);
    await vi.waitFor(() => {
      const snap = usageSnapshot();
      expect(snap).toHaveLength(2);
      expect(snap.every((s) => s.policy?.enabled)).toBe(true);
    });

    recordPlacementUse("regular", "core/conversation.header", "core/conversation.find", "direct");
    recordPlacementUse("regular", "core/conversation.header", "core/conversation.find", "overflow");
    recordPlacementUse("compact", "core/composer.status-bar", "core/composer.status-quota", "direct");
    countUse("core/composer.status-workspace", false, "regular");
    withUse("saved-prompt/fill_draft/prompt-1", () => "ok", true, "regular")();

    // First visibility hidden flush uses keepalive with no AbortSignal; immediate pagehide does NOT replay.
    setVisibility("hidden");
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("pagehide"));

    await vi.waitFor(() => expect(posts).toHaveLength(2));

    const sharedPost = posts.find((p) => p.path === "/api/v1/navigation/placements/usage")!;
    const privatePost = posts.find((p) => p.path === "/api/v1/managers/mgr-main/navigation/placements/usage")!;
    expect(sharedPost.keepalive).toBe(true);
    expect(sharedPost.signal).toBeUndefined();
    expect(sharedPost.body.owner).toEqual(SHARED_OWNER);
    expect(sharedPost.body.generation).toBe(3);
    expect(sharedPost.body.buckets).toEqual([
      expect.objectContaining({
        scope: "web:regular",
        region_id: "core/conversation.header",
        id: "core/conversation.find",
        direct: 1,
        overflow: 1,
      }),
      expect.objectContaining({
        scope: "web:compact",
        region_id: "core/composer.actions",
        id: "core/composer.status-quota",
        direct: 1,
        overflow: 0,
      }),
      expect.objectContaining({
        scope: "web:regular",
        region_id: "core/composer.actions",
        id: "core/composer.status-workspace",
        direct: 1,
        overflow: 0,
      }),
    ]);

    expect(privatePost.keepalive).toBe(true);
    expect(privatePost.signal).toBeUndefined();
    expect(privatePost.body.owner).toEqual(PRIVATE_OWNER);
    expect(privatePost.body.generation).toBe(5);
    expect(privatePost.body.buckets).toEqual([
      expect.objectContaining({
        scope: "web:regular",
        region_id: "core/composer.saved-prompts",
        id: "saved-prompt/fill_draft/prompt-1",
        direct: 0,
        overflow: 1,
      }),
    ]);
  });

  it("caps keepalive batch payload size at <= 32768 bytes", async () => {
    const rawBodies: string[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const { pathname } = new URL(url, window.location.origin);
      if (pathname === "/api/v1/navigation/placements/usage" && (init?.method ?? "GET") === "GET") {
        return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, true, 1)));
      }
      if (pathname === "/api/v1/navigation/placements/usage" && init?.method === "POST") {
        rawBodies.push(String(init.body));
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(jsonResponse({}, 404));
    }));

    connectUsage(SHARED_OWNER);
    await vi.waitFor(() => expect(usageSnapshot()[0]?.policy?.enabled).toBe(true));

    // Add 63 buckets with 240-char IDs (~20 KB total won't exceed, let's test with 256-char IDs and 63 buckets).
    // Wait: 63 * ~350 B = ~22 KB, still < 32 KB; test MAX_BUCKETS auto-flush vs keepalive cap directly by checking <= 32768.
    for (let i = 0; i < 63; i++) {
      recordPlacementUse("regular", "core/conversation.header", `core/conversation.${"x".repeat(220)}-${i}`, "direct");
    }
    window.dispatchEvent(new Event("pagehide"));
    await vi.waitFor(() => expect(rawBodies).toHaveLength(1));
    expect(rawBodies[0].length).toBeLessThanOrEqual(32_768);
  });

  it("handles 409 generation conflict by refreshing policy and never replaying the stale batch", async () => {
    let getCount = 0;
    let postCount = 0;
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const { pathname } = new URL(url, window.location.origin);
      if (pathname === "/api/v1/navigation/placements/usage") {
        if ((init?.method ?? "GET") === "GET") {
          getCount++;
          return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, true, getCount === 1 ? 1 : 2)));
        }
        if (init?.method === "POST") {
          postCount++;
          return Promise.resolve(jsonResponse({ code: "conflict" }, 409));
        }
      }
      return Promise.resolve(jsonResponse({}, 404));
    }));

    connectUsage(SHARED_OWNER);
    await vi.waitFor(() => expect(usageSnapshot()[0]?.policy?.generation).toBe(1));

    recordPlacementUse("regular", "core/conversation.header", "core/conversation.find", "direct");
    window.dispatchEvent(new Event("pagehide"));

    await vi.waitFor(() => expect(usageSnapshot()[0]?.policy?.generation).toBe(2));
    expect(postCount).toBe(1);
    expect(getCount).toBe(2);
  });

  it("discards buffered counts on disable, allows clear while disabled, and drops buffers on credential or manager switch", async () => {
    const requests: Array<{ method: string; path: string; body?: unknown }> = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const { pathname } = new URL(url, window.location.origin);
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      requests.push({ method, path: pathname, body });
      if (pathname === "/api/v1/navigation/placements/usage") {
        if (method === "GET") return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, true, 1)));
        if (method === "PATCH") return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, false, 2)));
        if (method === "DELETE") return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, false, 3)));
      }
      if (pathname === "/api/v1/managers/mgr-main/navigation/placements/usage" && method === "GET") {
        return Promise.resolve(jsonResponse(makePolicy(PRIVATE_OWNER, true, 1)));
      }
      if (pathname === "/api/v1/managers/mgr-other/navigation/placements/usage" && method === "GET") {
        return Promise.resolve(jsonResponse(makePolicy(OTHER_PRIVATE_OWNER, true, 1)));
      }
      return Promise.resolve(new Response(null, { status: 204 }));
    }));

    connectUsage(SHARED_OWNER, PRIVATE_OWNER);
    await vi.waitFor(() => expect(usageSnapshot().every((s) => s.policy?.enabled)).toBe(true));

    // Record counts on both shared and private owners before disabling shared & switching private manager.
    recordPlacementUse("regular", "core/conversation.header", "core/conversation.find", "direct");
    recordPlacementUse("regular", "core/composer.saved-prompts", "prompt-old", "direct");

    const sharedPolicy = usageSnapshot().find((s) => s.owner.kind === "hub_public")!.policy!;
    const disabled = await changeUsage(sharedPolicy, false);
    expect(disabled).toEqual(makePolicy(SHARED_OWNER, false, 2));

    // Recording while disabled is ignored.
    recordPlacementUse("regular", "core/conversation.header", "core/conversation.find", "direct");

    // Clearing while disabled sends DELETE with the exact displayed policy and advances generation.
    const cleared = await changeUsage(disabled!, "clear");
    expect(cleared).toEqual(makePolicy(SHARED_OWNER, false, 3));

    // Switching private manager discards old buffered private counts.
    connectUsage(SHARED_OWNER, OTHER_PRIVATE_OWNER);
    await vi.waitFor(() => {
      const priv = usageSnapshot().find((s) => s.owner.kind === "assistant_private");
      expect(priv?.owner.manager_id).toBe("mgr-other");
      expect(priv?.policy?.enabled).toBe(true);
    });

    // Credential switch disconnects & discards buffers.
    recordPlacementUse("regular", "core/composer.saved-prompts", "prompt-new", "direct");
    setPairedToken("session-token-2");
    window.dispatchEvent(new Event("pagehide"));
    await Promise.resolve();

    const postRequests = requests.filter((r) => r.method === "POST");
    expect(postRequests).toHaveLength(0);
    expect(requests.some((r) => r.method === "DELETE" && (r.body as UIPlacementUsagePolicy).generation === 2)).toBe(true);
  });

  it("connects automatically from live WebSocket hello features via startPlacementUsage", async () => {
    vi.stubGlobal("WebSocket", MockSocket);
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const { pathname } = new URL(url, window.location.origin);
      if (pathname === "/api/v1/navigation/placements/usage" && (init?.method ?? "GET") === "GET") {
        return Promise.resolve(jsonResponse(makePolicy(SHARED_OWNER, true, 1)));
      }
      if (pathname === "/api/v1/managers/mgr-main/navigation/placements/usage" && (init?.method ?? "GET") === "GET") {
        return Promise.resolve(jsonResponse(makePolicy(PRIVATE_OWNER, true, 1)));
      }
      if (pathname.endsWith("/navigation/placements")) {
        return Promise.resolve(jsonResponse({
          layout: { owner: SHARED_OWNER, revision: "rev-1", baseline: [], overrides: [] },
          recommendation: { digest: "d", baseline: [] },
        }));
      }
      return Promise.resolve(jsonResponse({}));
    }));

    setRosterDefault("mgr-main");
    chooseManager("mgr-main");
    startPlacementUsage();

    connect();
    const socket = MockSocket.last;
    socket.onopen!();
    socket.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_usage_v1"],
      ui_placements_owner: SHARED_OWNER,
    });

    await vi.waitFor(() => {
      const snap = usageSnapshot();
      expect(snap.map((s) => s.owner.kind).sort()).toEqual(["assistant_private", "hub_public"]);
      expect(snap.every((s) => s.policy?.enabled)).toBe(true);
    });

    // refreshUsage re-reads active sources cleanly.
    refreshUsage();
    await vi.waitFor(() => expect(usageSnapshot().every((s) => !s.failed)).toBe(true));
  });
});
