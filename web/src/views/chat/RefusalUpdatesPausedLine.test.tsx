// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Session } from "../../lib/types";
import { RefusalUpdatesPausedLine } from "./RefusalUpdatesPausedLine";

const apiMock = vi.fn();
const toastMock = vi.fn();

vi.mock("../../lib/api", () => ({
  api: (...args: unknown[]) => apiMock(...args),
  enc: encodeURIComponent,
}));

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (...args: unknown[]) => toastMock(...args),
  };
});

const baseSession = (overrides: Partial<Session> = {}): Session => ({
  machine_id: "server",
  session_id: "conv_refused",
  title: "Refused Chat",
  cwd: "/repo",
  assistant: true,
  state: "idle",
  status: "done",
  updated_at: "2026-06-01T12:00:00Z",
  updates_paused: true,
  updates_paused_count: 4,
  ...overrides,
});

afterEach(() => {
  apiMock.mockReset();
  toastMock.mockReset();
  document.body.innerHTML = "";
});

describe("RefusalUpdatesPausedLine", () => {
  it("renders nothing when updates are not paused or for non-assistant sessions", () => {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ updates_paused: false })} />));
    expect(host.innerHTML).toBe("");
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ assistant: false })} />));
    expect(host.innerHTML).toBe("");
    act(() => root.unmount());
  });

  it("shows one status line with waiting count and Resume updates action, and posts on click", async () => {
    apiMock.mockResolvedValueOnce({ queued_count: 4 });
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ updates_paused_count: 4 })} />));

    const line = host.querySelector('[data-testid="refusal-updates-paused"]');
    expect(line).not.toBeNull();
    expect(line?.getAttribute("role")).toBe("status");
    expect(line?.textContent).toContain(t("chat-refusal.updates_paused"));
    expect(host.querySelector('[data-testid="refusal-waiting-count"]')?.textContent).toContain(
      t("chat-refusal.updates_waiting", { count: 4 }),
    );
    const actions = host.querySelector('[data-testid="refusal-updates-actions"]');
    expect(actions).not.toBeNull();

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]');
    expect(btn).not.toBeNull();
    expect(btn?.textContent).toContain(t("chat-refusal.resume_updates"));

    await act(async () => {
      btn!.click();
    });
    expect(apiMock).toHaveBeenCalledWith(
      "/assistant/conversations/conv_refused/relays/deliver",
      { method: "POST" },
    );
    expect(toastMock).toHaveBeenCalledWith(t("chat-refusal.updates_resumed"), "ok");
    act(() => root.unmount());
  });

  it("shows paused status without count when zero updates are waiting", () => {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ updates_paused_count: 0 })} />));

    const line = host.querySelector('[data-testid="refusal-updates-paused"]');
    expect(line?.textContent).toContain(t("chat-refusal.updates_paused"));
    act(() => root.unmount());
  });

  it("shows an error toast when resuming fails and disables the button when offline", async () => {
    apiMock.mockRejectedValueOnce(new Error("boom"));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} />));

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!;
    await act(async () => {
      btn.click();
    });
    expect(toastMock).toHaveBeenCalledWith(t("chat-refusal.updates_resume_failed"), "error");

    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} offline />));
    expect(host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')?.disabled).toBe(true);
    act(() => root.unmount());
  });

  it("tells an answer that comes late only in the conversation it belongs to", async () => {
    const answers: { resolve: (v: unknown) => void; reject: (e: Error) => void }[] = [];
    apiMock.mockImplementation(() => new Promise((resolve, reject) => answers.push({ resolve, reject })));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const button = () => host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!;
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} />));
    await act(async () => button().click());
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ session_id: "conv_other" })} />));
    await act(async () => button().click()); // the other conversation's button is not busy
    expect(apiMock).toHaveBeenLastCalledWith("/assistant/conversations/conv_other/relays/deliver", { method: "POST" });
    await act(async () => answers[0].reject(new Error("late")));
    expect(toastMock).not.toHaveBeenCalled();
    act(() => root.unmount());
    await act(async () => answers[1].resolve({ queued_count: 1 }));
    expect(toastMock).not.toHaveBeenCalled();
  });
});
