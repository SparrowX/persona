// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { isChunkError } from "./chunk-recovery";

const links = () => [...document.head.querySelectorAll("link")].map((l) => l.getAttribute("href"));
const load = async () => (await import("./rest-styles")).restStyles;

beforeEach(() => vi.resetModules());
afterEach(() => { document.head.innerHTML = ""; });

describe("the whole stylesheet", () => {
  it("is not asked for where the page links it itself", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./assets/all.css">';
    expect((await load())()).toBeUndefined();
  });

  it("takes the place of the first screen's part, before the stylesheets added since, once it is in", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css"><link rel="stylesheet" href="./page.css">';
    const restStyles = await load();
    const ready = restStyles();
    expect(restStyles()).toBe(ready);
    expect(links()).toEqual(["./part.css", "./all.css", "./page.css"]); // the part stays until the whole one applies
    document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.onload!(new Event("load"));
    await ready;
    expect(links()).toEqual(["./all.css", "./page.css"]);
  });

  it("keeps the first screen's part when the whole one fails, and asks again next time", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
    const restStyles = await load();
    const first = restStyles()!;
    document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.onerror!(new Event("error"));
    const failure = await first.then(() => undefined, (error: unknown) => error);
    expect(isChunkError(failure)).toBe(true); // the page reloads once by itself, as for a script that is gone
    expect(links()).toEqual(["./part.css"]);
    expect(restStyles()).not.toBe(first);
    expect(links()).toEqual(["./part.css", "./all.css"]);
  });

  it("is asked for again by itself, and a piece of the drawn page never fails for want of it", async () => {
    vi.useFakeTimers();
    document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
    const { pieceStyles, restStyles } = await import("./rest-styles");
    void restStyles();
    const piece = pieceStyles();
    document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.onerror!(new Event("error"));
    await piece;
    expect(pieceStyles()).toBeUndefined(); // nor does it ask again
    expect(links()).toEqual(["./part.css"]);
    const drawn = vi.fn();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(links()).toEqual(["./part.css", "./all.css"]);
    void pieceStyles()!.then(drawn);
    await vi.advanceTimersByTimeAsync(2_999);
    expect(drawn).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(drawn).toHaveBeenCalled();
    vi.useRealTimers();
  });

  it("is tried again once in half a minute, however often it failed before", async () => {
    vi.useFakeTimers();
    document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
    const restStyles = await load();
    const fails = () => document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.onerror!(new Event("error"));
    for (let n = 0; n < 3; n++) {
      void restStyles();
      fails();
      await vi.advanceTimersByTimeAsync(5_000);
    }
    await vi.advanceTimersByTimeAsync(24_999); // half a minute from the last one, not from each
    expect(links()).toEqual(["./part.css"]);
    await vi.advanceTimersByTimeAsync(1);
    expect(links()).toEqual(["./part.css", "./all.css"]);
    vi.useRealTimers();
  });

  it("goes behind what is still on its way, but not once a press asked for it", async () => {
    const part = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
    const priority = () => document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.fetchPriority;
    document.head.innerHTML = part;
    (await load())();
    expect(priority()).toBe("low");
    vi.resetModules();
    document.head.innerHTML = part;
    void (await import("./first-screen-gate")).deferMainRestCatalog();
    window.dispatchEvent(new Event("pointerdown")); // a finger, too: a touch counts as an activation only when it lifts
    (await load())();
    expect(priority()).not.toBe("low");
  });
});
