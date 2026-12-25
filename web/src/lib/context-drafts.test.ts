// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./router", async (importOriginal) => {
  const router = await importOriginal<typeof import("./router")>();
  return { parse: router.parse, routePath: router.routePath, navigate: vi.fn(), routeAt: () => null };
});
vi.mock("./api", () => ({
  api: vi.fn(),
  enc: encodeURIComponent,
  onCredentialChange: () => () => {},
  onClientCompatRefusal: () => () => {},
  credentialOwner: () => "synthetic-owner",
  getToken: () => "synthetic-token",
  isTemporaryViewSession: () => false,
  ApiError: class extends Error {},
}));

import { addContext, getContexts, newContext, removeContext, resetContextsForTests } from "./links";

const key = "synthetic-machine/synthetic-conversation";

beforeEach(() => {
  localStorage.clear();
  resetContextsForTests();
});

describe("context draft persistence", () => {
  it("survives a module memory reset through synchronous local storage and is removed with the chip", () => {
    const ref = newContext("context", "Synthetic document", "/synthetic/doc", "A synthetic excerpt");
    addContext(key, ref);
    expect(JSON.parse(localStorage.getItem(`context:${key}`) ?? "[]")).toMatchObject([{ id: ref.id, title: ref.title }]);

    resetContextsForTests();
    expect(getContexts(key)).toEqual([ref]);

    removeContext(key, ref.id);
    expect(getContexts(key)).toEqual([]);
    expect(localStorage.getItem(`context:${key}`)).toBeNull();
  });

  it("ignores an unreadable stored context entry without blocking new refs", () => {
    localStorage.setItem(`context:${key}`, "{not json");
    expect(getContexts(key)).toEqual([]);
    const ref = newContext("context", "Synthetic page", "https://example.invalid/page", "Synthetic passage");
    addContext(key, ref);
    expect(getContexts(key)).toEqual([ref]);
  });
});
