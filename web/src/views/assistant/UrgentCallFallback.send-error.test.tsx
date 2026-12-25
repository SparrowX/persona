// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { IncomingCallView } from "./IncomingCall";

const { api } = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));

const { UrgentCallFallback } = await import("./UrgentCallFallback");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const call = { id: "call-1", title: "Release is blocked", machine_id: "box", conversation_id: "s1" } as unknown as IncomingCallView;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  api.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<UrgentCallFallback call={call} onDone={() => {}} />));
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const field = () => host.querySelector<HTMLInputElement>('[data-testid="walkie-talkie-input"]')!;
const send = () => host.querySelector<HTMLButtonElement>('[data-testid="walkie-talkie-send"]')!;
const alertText = () => host.querySelector('[role="alert"]')?.textContent;

const type = (value: string) => act(() => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field(), value);
  field().dispatchEvent(new Event("input", { bubbles: true }));
});

it.each([
  ["the hub does not know", new ApiError(502, "No answer", { delivered: "unknown" })],
  ["a proxy timed out", new ApiError(504, "<html>gateway</html>", {})],
  ["the request timed out", new ApiError(408, "Timed out", {})],
  ["the connection dropped", new TypeError("Failed to fetch")],
])("does not call a reply unsent when %s", async (_, lost) => {
  type("On my way");
  api.mockRejectedValueOnce(lost);
  await act(async () => send().click());
  expect(alertText()).toBe(t("assistant-urgentcall.fallback_send_unconfirmed"));
  expect(field().value).toBe("On my way");
  expect(send().disabled).toBe(false);
});

it("keeps what is typed while a reply is on its way", async () => {
  let answer!: (v: unknown) => void;
  api.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
  type("On my way");
  await act(async () => send().click());
  type("Ten minutes");
  await act(async () => answer({}));
  expect(field().value).toBe("Ten minutes");
});

it("says why a reply was not sent, keeps it in the field, and clears the message on the next attempt", async () => {
  type("On my way");
  api.mockRejectedValueOnce(new ApiError(503, "This computer is offline", { error: "This computer is offline", code: "machine_offline", delivered: "none" }));
  await act(async () => send().click());
  expect(alertText()).toBe(t("assistant-urgentcall.fallback_send_failed", { error: "This computer is offline" }));
  expect(field().value).toBe("On my way");
  expect(send().disabled).toBe(false);

  let answer!: (v: unknown) => void;
  api.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
  await act(async () => send().click());
  expect(alertText()).toBeUndefined();
  await act(async () => answer({}));
  expect(alertText()).toBeUndefined();
  expect(field().value).toBe("");
  expect(host.textContent).toContain("On my way");
  expect(api).toHaveBeenCalledTimes(2);
});
