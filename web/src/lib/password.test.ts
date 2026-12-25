import { afterEach, describe, expect, it, vi } from "vitest";
import { UNREVOKED_KEY } from "./auth";
import { loginWithPassword, PakeClient, passwordSuite, readNativeLogin, registerPassword } from "./password";

class PakeWorker {
  onmessage?: (e: { data: unknown }) => void;
  onerror?: () => void;
  terminated = false;
  postMessage({ id, input }: { id: number; input: { op: string } }) {
    queueMicrotask(() => this.onmessage?.({ data: { id, message: `blinded-${input.op}` } }));
  }
  terminate() { this.terminated = true; }
}

afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

describe("password protocol transport", () => {
  it("sends only protocol messages during registration and login", async () => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("Worker", PakeWorker);
    const password = "never-send-this-password";
    const adminBodies: unknown[] = [];
    await registerPassword(password, "revision", false, async <T>(path: string, _method: "POST", body: unknown) => {
      adminBodies.push(body);
      return (path.endsWith("/start") ? { session: "r", message: "server-registration", identity: "hub", suite: passwordSuite } : {}) as T;
    });
    const fetch = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify({ session: "s", message: "server-proof", identity: "hub", suite: passwordSuite })))
      .mockResolvedValueOnce(new Response(JSON.stringify({ token: "jd_device", id: "dev_device", hub_id: "hub" })));
    vi.stubGlobal("fetch", fetch);
    expect(await loginWithPassword(password, null)).toMatchObject({ token: "jd_device" });
    const bodies = [...adminBodies, ...fetch.mock.calls.map((c) => JSON.parse(c[1].body))];
    expect(JSON.stringify(bodies)).not.toContain(password);
    for (const body of bodies) expect(body).not.toHaveProperty("password");
    expect(fetch.mock.calls[0][1]).toMatchObject({ redirect: "error", cache: "no-store", credentials: "omit" });
  });

  it("rejects insecure contexts before starting password work", async () => {
    vi.stubGlobal("isSecureContext", false);
    const fetch = vi.fn(); vi.stubGlobal("fetch", fetch);
    await expect(loginWithPassword("password", null)).rejects.toThrow("HTTPS");
    expect(fetch).not.toHaveBeenCalled();
  });

  it("validates the native authorization request without accepting redirect destinations", () => {
    const state = "S".repeat(43), challenge = "C".repeat(43);
    const href = `https://hub.example/login/device#state=${state}&challenge=${challenge}&kind=phone&name=Phone`;
    expect(readNativeLogin(href)).toEqual({ state, challenge, kind: "phone", name: "Phone" });
    expect(() => readNativeLogin(href.replace(challenge, "invalid"))).toThrow();
    for (const key of ["state", "challenge", "kind", "name"]) {
      expect(() => readNativeLogin(`${href}&${key}=duplicate`)).toThrow();
    }
    expect(readNativeLogin("https://hub.example/")).toBeNull();
  });

  it("terminates stalled password computation and rejects further work", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("isSecureContext", true);
    class StalledWorker extends PakeWorker { postMessage() {} }
    vi.stubGlobal("Worker", StalledWorker);
    const client = new PakeClient();
    const result = expect(client.call("login-start", { password: "test" })).rejects.toThrow("超时");
    await vi.advanceTimersByTimeAsync(120_000);
    await result;
    await expect(client.call("login-start")).rejects.toThrow("已结束");
  });

  it("sends replaces for a previous browser token and clears the unrevoked marker", async () => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("Worker", PakeWorker);
    const store = new Map<string, string>([[UNREVOKED_KEY, "dev_old_web"]]);
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => { store.set(k, v); },
      removeItem: (k: string) => { store.delete(k); },
    });
    const fetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s", message: "server-proof", identity: "hub", suite: passwordSuite })))
      .mockResolvedValueOnce(new Response(JSON.stringify({ token: "jd_new", id: "dev_new", hub_id: "hub" })));
    vi.stubGlobal("fetch", fetch);

    await loginWithPassword("secret-pass", null);
    const startBody = JSON.parse(fetch.mock.calls[0][1].body);
    expect(startBody.replaces).toBe("dev_old_web");
    expect(store.has(UNREVOKED_KEY)).toBe(false);
  });

  it("propagates 400 from /start instead of silently retrying without replaces", async () => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("Worker", PakeWorker);
    const store = new Map<string, string>([[UNREVOKED_KEY, "dev_old_web"]]);
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => { store.set(k, v); },
      removeItem: (k: string) => { store.delete(k); },
    });
    const fetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: "invalid request" }), { status: 400 }));
    vi.stubGlobal("fetch", fetch);

    await expect(loginWithPassword("secret-pass", null)).rejects.toThrow("invalid request");
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(JSON.parse(fetch.mock.calls[0][1].body).replaces).toBe("dev_old_web");
    expect(store.get(UNREVOKED_KEY)).toBe("dev_old_web");
  });

  it("omits replaces when replaces option is false for older hubs", async () => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("Worker", PakeWorker);
    const store = new Map<string, string>([[UNREVOKED_KEY, "dev_old_web"]]);
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => { store.set(k, v); },
      removeItem: (k: string) => { store.delete(k); },
    });
    const fetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s", message: "server-proof", identity: "hub", suite: passwordSuite })))
      .mockResolvedValueOnce(new Response(JSON.stringify({ token: "jd_new", id: "dev_new", hub_id: "hub" })));
    vi.stubGlobal("fetch", fetch);

    expect(await loginWithPassword("secret-pass", null, { replaces: false })).toMatchObject({ id: "dev_new" });
    expect(JSON.parse(fetch.mock.calls[0][1].body)).not.toHaveProperty("replaces");
    expect(store.has(UNREVOKED_KEY)).toBe(false);
  });

  it.each([
    { label: "410 gone", status: 410, body: { code: "expired", error: "expired" } },
    { label: "404 missing flow", status: 404, body: { error: "not found" } },
    { label: "401 post-PAKE lost flow", status: 401, body: { code: "bad_password", error: "invalid proof" } },
  ])("auto-rebuilds password login once on $label at /finish across a rolling switchover", async ({ status, body }) => {
    vi.stubGlobal("isSecureContext", true);
    const workers: PakeWorker[] = [];
    class TrackingWorker extends PakeWorker {
      constructor() { super(); workers.push(this); }
    }
    vi.stubGlobal("Worker", TrackingWorker);
    const fetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s-old", message: "ke2-old", identity: "hub", suite: passwordSuite })))
      .mockResolvedValueOnce(new Response(JSON.stringify(body), { status }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s-new", message: "ke2-new", identity: "hub", suite: passwordSuite })))
      .mockResolvedValueOnce(new Response(JSON.stringify({ token: "jd_recovered", id: "dev_recovered", hub_id: "hub" })));
    vi.stubGlobal("fetch", fetch);

    expect(await loginWithPassword("valid-pass", null)).toMatchObject({ token: "jd_recovered", id: "dev_recovered" });
    expect(fetch).toHaveBeenCalledTimes(4);
    expect(workers).toHaveLength(2);
    expect(workers.every((w) => w.terminated)).toBe(true);
    expect(JSON.parse(fetch.mock.calls[3][1].body).session).toBe("s-new");
  });

  it("caps password login auto-rebuilds at one and never retries wrong password or network/rate-limit failures", async () => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("Worker", PakeWorker);

    // Persistent 410 on /finish stops after exactly 1 auto-rebuild (2 start + 2 finish = 4 calls).
    const persistent = vi.fn((url: string) => {
      if (url.endsWith("/start")) {
        return Promise.resolve(new Response(JSON.stringify({ session: "s", message: "ke2", identity: "hub", suite: passwordSuite })));
      }
      return Promise.resolve(new Response(JSON.stringify({ code: "expired", error: "flow expired" }), { status: 410 }));
    });
    vi.stubGlobal("fetch", persistent);
    await expect(loginWithPassword("valid-pass", null)).rejects.toThrow("flow expired");
    expect(persistent).toHaveBeenCalledTimes(4);

    // Network failure or 429 on /finish is never auto-rebuilt.
    const rateLimited = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s", message: "ke2", identity: "hub", suite: passwordSuite })))
      .mockResolvedValueOnce(new Response(JSON.stringify({ code: "rate_limited", error: "too many requests" }), { status: 429 }));
    vi.stubGlobal("fetch", rateLimited);
    await expect(loginWithPassword("valid-pass", null)).rejects.toThrow("too many requests");
    expect(rateLimited).toHaveBeenCalledTimes(2);

    const networkErr = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s", message: "ke2", identity: "hub", suite: passwordSuite })))
      .mockRejectedValueOnce(new TypeError("network down"));
    vi.stubGlobal("fetch", networkErr);
    await expect(loginWithPassword("valid-pass", null)).rejects.toThrow("network down");
    expect(networkErr).toHaveBeenCalledTimes(2);

    // Wrong password fails locally inside OPAQUE login-finish without ever calling /finish or retrying.
    class WrongPasswordWorker extends PakeWorker {
      override postMessage({ id, input }: { id: number; input: { op: string } }) {
        queueMicrotask(() => {
          if (input.op === "login-finish") this.onmessage?.({ data: { id, error: "wrong password" } });
          else this.onmessage?.({ data: { id, message: `blinded-${input.op}` } });
        });
      }
    }
    vi.stubGlobal("Worker", WrongPasswordWorker);
    const wrongFetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ session: "s", message: "ke2", identity: "hub", suite: passwordSuite })));
    vi.stubGlobal("fetch", wrongFetch);
    await expect(loginWithPassword("bad-pass", null)).rejects.toThrow("wrong password");
    expect(wrongFetch).toHaveBeenCalledTimes(1);
  });

  it("auto-rebuilds password registration at most once on invalid_registration and never retries stale_settings", async () => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("Worker", PakeWorker);

    let finishCalls = 0;
    let startCalls = 0;
    await registerPassword("valid-registration-pass", "rev-1", false, async <T>(path: string) => {
      if (path.endsWith("/start")) {
        startCalls += 1;
        return { session: `reg-${startCalls}`, message: "srv-reg", identity: "hub", suite: passwordSuite } as T;
      }
      finishCalls += 1;
      if (finishCalls === 1) {
        throw Object.assign(new Error("registration expired"), { status: 400, code: "invalid_registration" });
      }
      return {} as T;
    });
    expect(startCalls).toBe(2);
    expect(finishCalls).toBe(2);

    // Persistent 400 invalid_registration stops after 1 auto-rebuild (2 total attempts).
    let persistentStarts = 0;
    await expect(registerPassword("valid-registration-pass", "rev-1", false, async <T>(path: string) => {
      if (path.endsWith("/start")) {
        persistentStarts += 1;
        return { session: `reg-${persistentStarts}`, message: "srv-reg", identity: "hub", suite: passwordSuite } as T;
      }
      throw Object.assign(new Error("registration expired"), { status: 400, code: "invalid_registration" });
    })).rejects.toThrow("registration expired");
    expect(persistentStarts).toBe(2);

    // 409 stale_settings must never be retried automatically.
    let staleStarts = 0;
    await expect(registerPassword("valid-registration-pass", "rev-1", false, async <T>(path: string) => {
      if (path.endsWith("/start")) {
        staleStarts += 1;
        return { session: "reg-stale", message: "srv-reg", identity: "hub", suite: passwordSuite } as T;
      }
      throw Object.assign(new Error("stale settings"), { status: 409, code: "stale_settings" });
    })).rejects.toThrow("stale settings");
    expect(staleStarts).toBe(1);
  });
});
