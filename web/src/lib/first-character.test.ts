import { afterEach, expect, it, vi } from "vitest";

const load = async () => {
  vi.resetModules();
  return (await import("./first-character")).firstCharacter;
};
afterEach(() => vi.unstubAllGlobals());

it("takes a name's whole first character, as written", async () => {
  const firstCharacter = await load();
  expect(["🦊 Fox", "👩‍💻 dev", "🇯🇵 Tokyo", "e\u0301lan", " sam", "李雷", "  "].map(firstCharacter))
    .toEqual(["🦊", "👩‍💻", "🇯🇵", "e\u0301", "s", "李", ""]);
});

it("takes the first code point in a browser without Intl.Segmenter", async () => {
  vi.stubGlobal("Intl", {});
  const firstCharacter = await load();
  expect(["🦊 Fox", "sam", ""].map(firstCharacter)).toEqual(["🦊", "s", ""]);
});
