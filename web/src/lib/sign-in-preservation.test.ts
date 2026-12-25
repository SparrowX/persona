import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  dismissSignInRequired,
  finishSignInPreservation,
  preserveForSignInReload,
  registerSignInPreserver,
  resetSignInPreservationForTests,
  signInPreservationState,
  subscribeSignInPreservation,
} from "./sign-in-preservation";

beforeEach(() => {
  resetSignInPreservationForTests();
});

describe("sign-in reload preservation", () => {
  it("flushes every owner before checking stored work and defers reload when a draft remains", () => {
    const order: string[] = [];
    registerSignInPreserver({
      hasWork: () => { order.push("draft-work"); return false; },
    });
    registerSignInPreserver({
      flush: () => { order.push("composer-flush"); },
      hasWork: () => { order.push("composer-work"); return true; },
    });

    expect(preserveForSignInReload()).toBe(false);
    expect(order).toEqual(["composer-flush", "draft-work", "composer-work"]);
    expect(signInPreservationState()).toMatchObject({ required: true });
  });

  it("allows an immediate reload when no owner holds work", () => {
    const flush = vi.fn();
    registerSignInPreserver({ flush, hasWork: () => false });
    expect(preserveForSignInReload()).toBe(true);
    expect(flush).toHaveBeenCalledOnce();
    expect(signInPreservationState().required).toBe(false);
  });

  it("waits for asynchronous image writes before the explicit sign-in action continues", async () => {
    let finishWrite!: () => void;
    const write = new Promise<void>((resolve) => { finishWrite = resolve; });
    registerSignInPreserver({ hasWork: () => true, pending: () => write });

    expect(preserveForSignInReload()).toBe(false);
    expect(signInPreservationState().saving).toBe(true);
    let done = false;
    const finishing = finishSignInPreservation().then(() => { done = true; });
    await Promise.resolve();
    expect(done).toBe(false);
    finishWrite();
    await finishing;
    expect(signInPreservationState()).toMatchObject({ required: true, saving: false, persistenceFailed: false });
  });

  it("blocks the explicit reload when a durable image write reports failure", async () => {
    registerSignInPreserver({ hasWork: () => true, pending: async () => false });
    expect(preserveForSignInReload()).toBe(false);
    expect(await finishSignInPreservation()).toBe(false);
    expect(signInPreservationState()).toMatchObject({ required: true, persistenceFailed: true });
  });

  it("does not republish a required notice when recovery lands while writes are finishing", async () => {
    let finishWrite!: (ok: boolean) => void;
    registerSignInPreserver({ hasWork: () => true, pending: () => new Promise<boolean>((resolve) => { finishWrite = resolve; }) });
    preserveForSignInReload();
    const finishing = finishSignInPreservation();
    dismissSignInRequired();
    finishWrite(true);
    expect(await finishing).toBe(true);
    expect(signInPreservationState().required).toBe(false);
  });

  it("publishes notice changes and can be dismissed", () => {
    const listener = vi.fn();
    const unsubscribe = subscribeSignInPreservation(listener);
    registerSignInPreserver({ hasWork: () => true });
    preserveForSignInReload();
    expect(listener).toHaveBeenCalled();
    dismissSignInRequired();
    expect(signInPreservationState()).toMatchObject({ required: false, saving: false, persistenceFailed: false });
    unsubscribe();
  });
});
