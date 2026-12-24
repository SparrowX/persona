// @vitest-environment jsdom
// Settings › Meetings: verifies default-off real-time auto-explanations, default context/filter guidance saving,
// private questions toggle (hides channel selector when off), and direct vs main_chat channel switching.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MeetingCompanionRows, type MeetingCompanionPatch } from "./MeetingCompanionRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function setControlValue(el: HTMLTextAreaElement | HTMLSelectElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLSelectElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

describe("MeetingCompanionRows", () => {
  it("renders defaults (explainer off, private ask on in direct mode) and saves changes", async () => {
    const writes: MeetingCompanionPatch[] = [];
    const onSave = vi.fn(async (patch: MeetingCompanionPatch) => {
      writes.push(patch);
      return true;
    });

    await act(async () => {
      root.render(
        <MeetingCompanionRows
          liveExplainer={false}
          liveExplainerContext=""
          privateAskEnabled={true}
          privateAskMode="direct"
          disabled={false}
          onSave={onSave}
        />,
      );
    });

    const switches = [...host.querySelectorAll('button[role="switch"]')] as HTMLButtonElement[];
    expect(switches).toHaveLength(2);
    expect(switches[0].getAttribute("aria-checked")).toBe("false");
    expect(switches[1].getAttribute("aria-checked")).toBe("true");

    const modeSelect = host.querySelector('[data-testid="meeting-private-ask-mode"]') as HTMLSelectElement;
    expect(modeSelect).not.toBeNull();
    expect(modeSelect.value).toBe("direct");

    // Toggle real-time auto-explanations on.
    await act(async () => {
      switches[0].click();
    });
    expect(writes[0]).toEqual({ meeting_live_explainer: true });

    // Edit and save default context guidance.
    const ctxInput = host.querySelector('[data-testid="meeting-live-explainer-context-input"]') as HTMLTextAreaElement;
    const saveBtn = host.querySelector('[data-testid="meeting-live-explainer-context-save"]') as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(true);
    await act(async () => {
      setControlValue(ctxInput, "Distributed systems & ML inference talks");
    });
    expect(saveBtn.disabled).toBe(false);
    await act(async () => {
      saveBtn.click();
    });
    expect(writes[1]).toEqual({ meeting_live_explainer_context: "Distributed systems & ML inference talks" });

    // Switch private question channel to main_chat.
    await act(async () => {
      setControlValue(modeSelect, "main_chat");
    });
    expect(writes[2]).toEqual({ meeting_private_ask_mode: "main_chat" });

    // Toggle private questions off.
    await act(async () => {
      switches[1].click();
    });
    expect(writes[3]).toEqual({ meeting_private_ask_enabled: false });
  });

  it("hides the private question channel selector when private questions are disabled", async () => {
    await act(async () => {
      root.render(
        <MeetingCompanionRows
          liveExplainer={false}
          liveExplainerContext=""
          privateAskEnabled={false}
          privateAskMode="direct"
          disabled={false}
          onSave={async () => true}
        />,
      );
    });
    expect(host.querySelector('[data-testid="meeting-private-ask-mode"]')).toBeNull();
  });
});
