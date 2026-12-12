// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import { AgyQuotaNotice } from "./AgyQuotaNotice";

const { read, open } = vi.hoisted(() => ({ read: vi.fn(), open: vi.fn() }));
vi.mock("../../lib/conversation-switch", () => ({ conversationSwitchState: read }));
vi.mock("../../lib/model-switch", () => ({ requestModelPicker: open }));
vi.mock("./ModelPill", () => ({ assistantPickerKey: (machine: string, id: string) => `assistant:${machine}/${id}` }));
vi.mock("../../i18n", () => ({ t: (key: string) => key }));

const session = { machine_id: "machine", session_id: "chat", launcher: "agy@work" } as Session;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  read.mockReset();
  open.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

it("offers a manual account picker without starting a handoff", async () => {
  read.mockResolvedValue({ enabled: true, epoch: 1 });
  await act(async () => root.render(<AgyQuotaNotice session={session} assistant canPick />));
  expect(host.textContent).not.toContain("agy_handoff_pending");
  expect(open).not.toHaveBeenCalled();
  act(() => host.querySelector("button")?.click());
  expect(open).toHaveBeenCalledWith("assistant:machine/chat");
});

it("shows a handoff only when the Hub confirms it", async () => {
  read.mockResolvedValue({ enabled: true, epoch: 1, agy_fallback_handoff_pending: true });
  await act(async () => root.render(<AgyQuotaNotice session={session} assistant canPick />));
  expect(host.textContent).toContain("agy_handoff_pending");
  expect(host.querySelector("button")).toBeNull();
});
