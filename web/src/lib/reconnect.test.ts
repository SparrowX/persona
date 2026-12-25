import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { afterEvent, afterHello, GRACE_MS, graceUntil, helloResumes, isResumed, NO_CURSOR, REFUSED_FIRST_MS, REFUSED_MAX_MS, refusedDelay, RESTART_GRACE_MS, retryDelay, shownConn, wsQuery, type EventCursor } from "./reconnect";

describe("grace window", () => {
  it("keeps an ordinary drop invisible for 8 s, then shows it as before", () => {
    const d = { at: 1000, restart: false };
    expect(graceUntil(d)).toBe(1000 + GRACE_MS);
    expect(shownConn(d, 3, 1000)).toBe("online");
    expect(shownConn(d, 3, 1000 + GRACE_MS - 1)).toBe("online");
    expect(shownConn(d, 0, 1000 + GRACE_MS)).toBe("connecting");
    expect(shownConn(d, 2, 1000 + GRACE_MS)).toBe("offline");
  });

  it("keeps a restart invisible for 30 s", () => {
    const d = { at: 0, restart: true };
    expect(shownConn(d, 20, RESTART_GRACE_MS - 1)).toBe("online");
    expect(shownConn(d, 20, RESTART_GRACE_MS)).toBe("offline");
  });

  it("without a drop that began online, shows what it always did", () => {
    expect(shownConn(null, 0, 0)).toBe("connecting");
    expect(shownConn(null, 1, 0)).toBe("connecting");
    expect(shownConn(null, 2, 0)).toBe("offline");
  });
});

describe("retry delay", () => {
  it("after a restart: 150–400 ms, then every 0.5–1 s for 30 s", () => {
    expect(retryDelay(0, true, 0, 0)).toBe(150);
    expect(retryDelay(0, true, 0, 0.999)).toBeLessThan(400);
    expect(retryDelay(1, true, 5_000, 0)).toBe(500);
    expect(retryDelay(9, true, 29_000, 0.999)).toBeLessThan(1000);
  });

  it("after the quick phase, and after an ordinary drop: fast once, then the old backoff", () => {
    expect(retryDelay(0, true, 30_000, 0.999)).toBeLessThanOrEqual(600);
    expect(retryDelay(0, false, 0, 0.999)).toBeLessThanOrEqual(600);
    expect(retryDelay(1, false, 0, 0.5)).toBe(1200);
    expect(retryDelay(2, false, 0, 0.5)).toBe(2400);
    expect(retryDelay(10, false, 0, 0.5)).toBe(15_000);
  });

  it("after refusals while the sign-in works: doubles from 5 s to a 2 min cap, ±20%, never under Retry-After (#28863)", () => {
    expect(refusedDelay(1, 0.5)).toBe(REFUSED_FIRST_MS);
    expect(refusedDelay(2, 0.5)).toBe(2 * REFUSED_FIRST_MS);
    expect(refusedDelay(3, 0.5)).toBe(4 * REFUSED_FIRST_MS);
    expect(refusedDelay(50, 0.5)).toBe(REFUSED_MAX_MS);
    expect(refusedDelay(1, 0)).toBe(0.8 * REFUSED_FIRST_MS);
    expect(refusedDelay(50, 0.999)).toBeLessThan(1.2 * REFUSED_MAX_MS);
    expect(refusedDelay(50, 0)).toBeGreaterThanOrEqual(0.8 * REFUSED_MAX_MS);
    expect(refusedDelay(1, 0.5, 900_000)).toBe(900_000);
    // never the ordinary backoff's pace: no refused wait is under 4 s
    for (let n = 1; n < 20; n++) expect(refusedDelay(n, 0)).toBeGreaterThanOrEqual(4_000);
  });
});

describe("event cursor", () => {
  it("adds the resume point to the socket's query only once there is a stream, without any token", () => {
    const admission = "platform=web&client_protocol=3&min_hub_protocol=1";
    expect(wsQuery(NO_CURSOR)).toBe(admission);
    expect(wsQuery({ stream: "s1", seq: 42 })).toBe(`event_stream=s1&event_seq=42&${admission}`);
    expect(wsQuery(NO_CURSOR, ["sessions_delta"])).toBe(`features=sessions_delta&${admission}`);
    expect(wsQuery({ stream: "s1", seq: 42 }, ["sessions_delta"])).toBe(`event_stream=s1&event_seq=42&features=sessions_delta&${admission}`);
  });

  it("follows numbered broadcasts, ignores the rest and older numbers", () => {
    let c = afterHello(NO_CURSOR, { type: "hello", event_stream: "s1", event_seq: 10 });
    expect(c).toEqual({ stream: "s1", seq: 10 });
    c = afterEvent(c, { type: "sessions", event_seq: 11 });
    c = afterEvent(c, { type: "items" });
    c = afterEvent(c, { type: "todos", event_seq: 9 });
    expect(c).toEqual({ stream: "s1", seq: 11 });
  });

  it("a full hello covers up to its number; a resumed one waits for the replay", () => {
    const c = { stream: "s1", seq: 11 };
    expect(afterHello(c, { event_stream: "s1", event_seq: 20 })).toEqual({ stream: "s1", seq: 20 });
    const resumed = afterHello(c, { event_stream: "s1", event_seq: 20, resumed: true });
    expect(resumed).toEqual(c);
    expect(afterEvent(resumed, { type: "machines", event_seq: 12 })).toEqual({ stream: "s1", seq: 12 });
  });

  it("starts over on another stream, and forgets it with a hub that numbers nothing", () => {
    expect(afterHello({ stream: "s1", seq: 99 }, { event_stream: "s2", event_seq: 3 })).toEqual({ stream: "s2", seq: 3 });
    expect(afterHello({ stream: "s1", seq: 99 }, { type: "hello" })).toEqual(NO_CURSOR);
    expect(afterEvent(NO_CURSOR, { event_seq: 5 })).toEqual(NO_CURSOR);
  });

  it("only resumed: true is a resume", () => {
    expect(isResumed({ resumed: true })).toBe(true);
    expect(isResumed({ resumed: false })).toBe(false);
    expect(isResumed({})).toBe(false);
  });
});

describe("resumed hello requires the same non-empty stream (I8_ResumedNeedsCursor)", () => {
  const cursors: EventCursor[] = [NO_CURSOR, { stream: "a", seq: 11 }];
  const streams: Array<string | undefined> = [undefined, "", " ", "a", "b"];
  const resumedFlags = [false, true];
  const eventSeq = 20;

  it("helloResumes covers the full cursor x stream x resumed matrix", () => {
    for (const prev of cursors) {
      for (const stream of streams) {
        for (const resumed of resumedFlags) {
          const hello: Record<string, unknown> = { type: "hello", resumed };
          if (stream !== undefined) hello.event_stream = stream;
          const expected = prev.stream === "a" && stream === "a" && resumed;
          expect(helloResumes(prev, hello), `${prev.stream || "NO_CURSOR"} ${JSON.stringify(stream)} ${resumed}`).toBe(expected);
        }
      }
    }
  });

  it("afterHello covers the full cursor x stream x resumed matrix and matches normalized dispatch", () => {
    for (const prev of cursors) {
      for (const stream of streams) {
        for (const resumed of resumedFlags) {
          const hello: Record<string, unknown> = { type: "hello", resumed, event_seq: eventSeq };
          if (stream !== undefined) hello.event_stream = stream;
          const effectiveResumed = helloResumes(prev, hello);
          const dispatched = resumed && !effectiveResumed ? { ...hello, resumed: false } : hello;
          const expected: EventCursor = stream === undefined || stream === ""
            ? NO_CURSOR
            : stream !== prev.stream
              ? { stream, seq: eventSeq }
              : effectiveResumed
                ? prev
                : { stream, seq: Math.max(prev.seq, eventSeq) };
          const label = `${prev.stream || "NO_CURSOR"} ${JSON.stringify(stream)} ${resumed}`;
          expect(afterHello(prev, hello), label).toEqual(expected);
          expect(afterHello(prev, dispatched), label).toEqual(expected);
        }
      }
    }
  });

  it("isResumed rejects explicit empty or non-string event_stream values", () => {
    expect(isResumed({ resumed: true })).toBe(true);
    expect(isResumed({ resumed: true, event_stream: "s1" })).toBe(true);
    expect(isResumed({ resumed: true, event_stream: " " })).toBe(true);
    expect(isResumed({ resumed: true, event_stream: "" })).toBe(false);
    expect(isResumed({ resumed: true, event_stream: null })).toBe(false);
    expect(isResumed({ resumed: true, event_stream: 7 })).toBe(false);
    expect(isResumed({ resumed: false, event_stream: "s1" })).toBe(false);
    expect(isResumed({})).toBe(false);
  });

  type FixtureEvent = {
    kind: string;
    generation?: number;
    config?: { hub?: unknown; credential?: unknown } | null;
    old?: unknown;
    new?: unknown;
    meta?: { kind?: string; stream?: string; seq?: number; resumed?: boolean };
  };
  type FixtureState = {
    config?: { hub?: unknown; credential?: unknown } | null;
    socket?: string;
    generation?: number;
    cursor?: EventCursor | null;
    resumed?: boolean;
    background?: boolean;
  };
  type FixtureCase = {
    name: string;
    input: { events: FixtureEvent[] };
    expected: Array<{ state: FixtureState }>;
  };

  it("replays spec/fixtures/sync-driver/event_cursor.json with the same cursor and resumed states as Rust and Apple", () => {
    const path = fileURLToPath(new URL("../../../spec/fixtures/sync-driver/event_cursor.json", import.meta.url));
    const fixture = JSON.parse(readFileSync(path, "utf8")) as { cases: FixtureCase[] };
    expect(fixture.cases.map((c) => c.name)).toContain("empty_stream_hello_never_resumes");
    for (const testCase of fixture.cases) {
      let cursor: EventCursor = NO_CURSOR;
      let resumed = false;
      let generation = 0;
      let config: { hub?: unknown; credential?: unknown } | null = null;
      let background = false;
      let socket = "idle";
      testCase.input.events.forEach((event, index) => {
        if (event.kind === "connect") {
          const nextConfig = event.config ?? null;
          const same = config !== null && nextConfig !== null && config.hub === nextConfig.hub && config.credential === nextConfig.credential;
          if (!same) cursor = NO_CURSOR;
          config = nextConfig;
          resumed = false;
          if (!background) {
            generation++;
            socket = "connecting";
          } else {
            socket = "idle";
          }
        } else if (event.kind === "renew_credential") {
          if (config && event.old === config.credential && event.new !== config.credential) {
            config = { ...config, credential: event.new };
            if (!background && socket !== "idle") {
              generation++;
              socket = "connecting";
            }
          }
        } else if (event.kind === "background") {
          background = true;
          resumed = false;
          if (socket !== "idle") {
            generation++;
            socket = "idle";
          }
        } else if (event.kind === "foreground") {
          background = false;
          if (socket === "idle") {
            generation++;
            socket = "connecting";
          }
        } else if (event.kind === "frame" && event.generation === generation && event.meta) {
          const meta = event.meta;
          if (meta.kind === "hello") {
            const hello: Record<string, unknown> = { event_stream: meta.stream, event_seq: meta.seq, resumed: meta.resumed === true };
            const effectiveResumed = helloResumes(cursor, hello);
            if (hello.resumed === true && !effectiveResumed) hello.resumed = false;
            cursor = afterHello(cursor, hello);
            resumed = effectiveResumed;
            socket = "connected";
          } else if (meta.kind === "broadcast") {
            cursor = afterEvent(cursor, { event_seq: meta.seq });
          }
        }
        const expected = testCase.expected[index].state;
        const label = `${testCase.name} event ${index}`;
        expect(cursor, `${label} cursor`).toEqual(expected.cursor ?? NO_CURSOR);
        expect(resumed, `${label} resumed`).toBe(expected.resumed);
        expect(generation, `${label} generation`).toBe(expected.generation);
        expect(config, `${label} config`).toEqual(expected.config);
        expect(background, `${label} background`).toBe(expected.background);
        expect(socket, `${label} socket`).toBe(expected.socket);
      });
    }
  });
});
