import { expect, it, vi } from "vitest";

vi.mock("./outbox-receipts", () => { throw new Error("chunk gone"); });
vi.stubGlobal("localStorage", { length: 0, key: () => null, getItem: () => "test", setItem: () => {}, removeItem: () => {} });

const { ApiError } = await import("./api");
const { checkOutbox, keepFailed, settleOutbox } = await import("./outbox");
const { getState } = await import("./store");

it("keeps the message when the code that reads its receipt does not load", async () => {
  const id = "11111111-1111-4111-8111-111111111111", at = Date.now();
  keepFailed("m", "a", { id, text: "An earlier question", images: [], at }, new ApiError(502, "Delivery unknown", { delivered: "unknown" }));
  const body = { id, kind: "message", state: "done", model_input: "read", target: { path: "/api/v1/sessions/m/a/messages" } };
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(body)));
  expect(await checkOutbox("m", "a", id)).toBe("unavailable");
  settleOutbox("m", "a", [{ id: "later", text: "A later question", images: [], ts: new Date(at + 600_000).toISOString() }]);
  expect(getState().outbox["m/a"]).toHaveLength(1);
});
