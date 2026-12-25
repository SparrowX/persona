// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { OutboxEntry } from "./outbox";

vi.mock("./store", () => {
  const state = {
    outbox: {} as Record<string, OutboxEntry[]>,
    sessions: {} as Record<string, unknown[]>,
    assistant: null,
    features: [] as string[],
  };
  const listeners = new Set<() => void>();
  return {
    getState: () => state,
    setOutbox: (key: string, list: OutboxEntry[]) => {
      const next = { ...state.outbox };
      if (list.length) next[key] = list;
      else delete next[key];
      state.outbox = next;
      listeners.forEach((listener) => listener());
    },
    subscribe: (listener: () => void) => { listeners.add(listener); return () => listeners.delete(listener); },
    onHubEvent: () => () => {},
  };
});
vi.mock("../ui/atoms", async (actual) => ({ ...await actual<typeof import("../ui/atoms")>(), toast: vi.fn() }));

import { getState } from "./store";
import { credentialOwner } from "./api";
import { flushPayloadImages } from "./payload-images";
import { keepOutgoing, resetRestoredForTests, restoreOutbox } from "./outbox";

const entries = () => getState().outbox["synthetic/session"] ?? [];

beforeEach(() => {
  localStorage.clear();
  for (const key of Object.keys(getState().outbox)) delete getState().outbox[key];
  resetRestoredForTests();
});

describe("in-flight outbox image recovery", () => {
  it("restores the picture payload after a document reload instead of permanently marking it lost", async () => {
    const at = Date.now();
    const images = [{ mime: "image/png", data: "QUJDREVGRw==" }];
    keepOutgoing("synthetic/session", {
      id: "synthetic-flight", text: "Synthetic screenshot message", images, at, state: "sending",
    });
    await flushPayloadImages();
    // Cookie/proxy-only startup may have no bearer token; the first owner publication must not erase the payload.
    credentialOwner();

    // A new document has no memory image map, but its IndexedDB payload and local metadata remain.
    resetRestoredForTests();
    restoreOutbox("synthetic", "session");
    expect(entries()[0]).toMatchObject({ id: "synthetic-flight", images: [], lostImages: true });

    await expect.poll(() => entries()[0]?.images).toEqual(images);
    expect(entries()[0]?.lostImages).toBeUndefined();
  });
});
