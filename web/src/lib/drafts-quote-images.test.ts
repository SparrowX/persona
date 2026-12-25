// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { beforeEach, describe, expect, it } from "vitest";
import { flushPayloadImages } from "./payload-images";
import { addQuote, editNote, getQuotes, removeQuote, resetDraftStoresForTests } from "./drafts";

const key = "synthetic-machine/synthetic-quote";
const picture = { id: "comment-image-1", name: "synthetic.png", mime: "image/png", data: "QUJD" };

beforeEach(() => {
  localStorage.clear();
  resetDraftStoresForTests();
});

describe("quote image draft persistence", () => {
  it("keeps picture data out of local storage and restores it by quote id after memory resets", async () => {
    const quoteId = addQuote(key, { text: "Synthetic quoted passage", images: [picture] }, false);
    await flushPayloadImages();

    const stored = JSON.parse(localStorage.getItem(`quote:${key}`) ?? "[]");
    expect(stored[0].id).toBe(quoteId);
    expect(stored[0].images).toBeUndefined();

    resetDraftStoresForTests();
    expect(getQuotes(key).list[0].images).toBeUndefined();
    await expect.poll(() => getQuotes(key).list[0]?.images).toEqual([picture]);

    removeQuote(key, quoteId);
    await flushPayloadImages();
    resetDraftStoresForTests();
    expect(getQuotes(key).list).toEqual([]);
  });

  it("does not delete an unhydrated picture when an unrelated quote state update occurs", async () => {
    const quoteId = addQuote(key, { text: "Synthetic comment", images: [picture] }, false);
    await flushPayloadImages();
    resetDraftStoresForTests();

    expect(getQuotes(key).list[0].images).toBeUndefined();
    editNote(key, quoteId); // images are still undefined: hydration has not finished
    await expect.poll(() => getQuotes(key).list[0]?.images).toEqual([picture]);
  });
});
