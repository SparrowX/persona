// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ensureTodo, getState, reset } from "./store";

describe("ensureTodo", () => {
  let reads = 0;

  beforeEach(() => {
    reset();
    reads = 0;
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.includes("/todos")) {
        reads++;
        return new Response(JSON.stringify({ todos: [], todo_write_seq: 5 }), {
          status: 200,
          headers: { "Content-Type": "application/json", "X-Persona-Todo-Write-Seq": "5" },
        });
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
  });

  afterEach(() => {
    reset();
    vi.unstubAllGlobals();
  });

  it("coalesces concurrent unknown ids into one forced full read and records the confirmation", async () => {
    await Promise.all([ensureTodo("todo_missing_a", 5), ensureTodo("todo_missing_b", 5)]);
    expect(reads).toBe(1);
    expect(getState().todoWriteSeq).toBe(5);
    expect(getState().todoRefetchDone.todo_missing_a).toBeTypeOf("number");
    expect(getState().todoRefetchDone.todo_missing_b).toBeTypeOf("number");
    expect(getState().todoRefreshing).toBe(false);
  });
});
