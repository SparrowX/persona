// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearPayloadImages,
  deletePayloadImageNamespace,
  deletePayloadImages,
  flushPayloadImages,
  payloadImageWriteFailureCount,
  readPayloadImages,
  resetPayloadImagesForTests,
  savePayloadImages,
} from "./payload-images";

const images = [{ mime: "image/png", data: "QUJD" }];

beforeEach(async () => {
  vi.restoreAllMocks();
  await resetPayloadImagesForTests();
  await clearPayloadImages();
});

afterEach(async () => {
  await resetPayloadImagesForTests();
});

describe("durable payload image writes", () => {
  it("reports a failed commit and clears the failure only after a successful retry", async () => {
    const put = vi.spyOn(IDBObjectStore.prototype, "put").mockImplementationOnce(() => {
      throw new DOMException("synthetic quota failure", "QuotaExceededError");
    });
    await savePayloadImages("outbox", "failed-record", images);
    expect(await flushPayloadImages()).toBe(false);
    expect(payloadImageWriteFailureCount()).toBe(1);

    put.mockRestore();
    await savePayloadImages("outbox", "failed-record", images);
    expect(await flushPayloadImages()).toBe(true);
    expect(payloadImageWriteFailureCount()).toBe(0);
    await expect(readPayloadImages("outbox", "failed-record")).resolves.toEqual(images);
  });

  it("clears failure markers when records are deleted or the store is cleared", async () => {
    const put = vi.spyOn(IDBObjectStore.prototype, "put").mockImplementation(() => {
      throw new DOMException("synthetic quota failure", "QuotaExceededError");
    });
    await savePayloadImages("quote:synthetic/one", "a", images);
    await savePayloadImages("quote:synthetic/two", "b", images);
    expect(payloadImageWriteFailureCount()).toBe(2);
    put.mockRestore();

    const remove = vi.spyOn(IDBObjectStore.prototype, "delete").mockImplementationOnce(() => {
      throw new DOMException("synthetic delete failure", "InvalidStateError");
    });
    await deletePayloadImages("quote:synthetic/one", "a");
    expect(payloadImageWriteFailureCount()).toBe(1); // a failed delete never blocks sign-in
    remove.mockRestore();

    await deletePayloadImageNamespace("quote:synthetic/two");
    expect(payloadImageWriteFailureCount()).toBe(0);
    expect(await flushPayloadImages()).toBe(true);

    const putAgain = vi.spyOn(IDBObjectStore.prototype, "put").mockImplementationOnce(() => {
      throw new DOMException("synthetic quota failure", "QuotaExceededError");
    });
    await savePayloadImages("outbox", "clear-me", images);
    expect(payloadImageWriteFailureCount()).toBe(1);
    putAgain.mockRestore();
    await clearPayloadImages();
    expect(payloadImageWriteFailureCount()).toBe(0);
    expect(await flushPayloadImages()).toBe(true);
  });

  it("deletes only the exact quote namespace, not a sibling conversation sharing a prefix", async () => {
    await savePayloadImages("quote:synthetic/session", "quote-a", images);
    await savePayloadImages("quote:synthetic/session-two", "quote-b", images);
    await deletePayloadImageNamespace("quote:synthetic/session");

    await expect(readPayloadImages("quote:synthetic/session", "quote-a")).resolves.toBeUndefined();
    await expect(readPayloadImages("quote:synthetic/session-two", "quote-b")).resolves.toEqual(images);
  });
});
