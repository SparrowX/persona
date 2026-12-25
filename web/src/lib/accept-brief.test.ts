import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { acceptBrief } from "./accept-brief";
import { reset } from "./store";

const at = "2026-11-10T08:00:00Z";
let answers: ((r: Response) => void)[];
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const posts = () => vi.mocked(fetch).mock.calls.filter(([, init]) => init?.method === "POST").map(([, init]) => JSON.parse(String(init?.body)));
const settle = () => new Promise((done) => setTimeout(done, 20));

beforeEach(() => {
  answers = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => init?.method === "POST"
    ? new Promise<Response>((done) => answers.push(done)) : Promise.resolve(json({ todos: [] }))));
});
afterEach(() => { reset(); vi.unstubAllGlobals(); });

describe("one decision on screen twice", () => {
  it("sends the first answer only, and tells the other card the round is handled", async () => {
    const tray = acceptBrief("release", at, { option: "Preview" });
    const panel = acceptBrief("release", at, { option: "Stable" });
    await vi.waitFor(() => expect(answers).toHaveLength(1));
    answers[0](json({ delivered: "agent" }));
    await expect(tray).resolves.not.toBe("handled");
    await expect(panel).resolves.toBe("handled");
    expect(posts()).toEqual([{ asked_at: at, option: "Preview" }]);
  });

  it("fails both when the answer is refused, and takes the next press", async () => {
    const refusal = () => json({ error: "The hub is read-only", code: "read_only" }, 503);
    const both = [acceptBrief("release", at, { option: "Preview" }), acceptBrief("release", at, { option: "Preview" })];
    const failed = Promise.allSettled(both);
    await vi.waitFor(() => expect(answers).toHaveLength(1));
    answers[0](refusal());
    expect((await failed).map((r) => r.status)).toEqual(["rejected", "rejected"]);
    const again = acceptBrief("release", at, { option: "Stable" });
    await vi.waitFor(() => expect(answers).toHaveLength(2));
    answers[1](json({}));
    await expect(again).resolves.not.toBe("handled");
  });

  it("keeps rounds, tasks and managers apart, and a settled round open to a resend", async () => {
    void acceptBrief("release", at, { option: "Preview" }, "home");
    void acceptBrief("release", at, { option: "Preview" }, "work");
    void acceptBrief("release", "2026-11-10T09:00:00Z", { option: "Preview" }, "home");
    void acceptBrief("other", at, { option: "Preview" }, "home");
    await vi.waitFor(() => expect(answers).toHaveLength(4));
    answers.forEach((done) => done(json({})));
    await settle();
    void acceptBrief("release", at, { option: "Preview" }, "home");
    await vi.waitFor(() => expect(answers).toHaveLength(5));
    answers[4](json({}));
  });
});
