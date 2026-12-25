// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { VoiceUnavailableDialog } from "./VoiceCall";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  window.history.replaceState(null, "", "/persona");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("VoiceUnavailableDialog", () => {
  it("explains a voice extension that needs setup and opens its settings, without any vendor offer", async () => {
    const onClose = vi.fn();
    await act(async () => {
      root.render(
        <VoiceUnavailableDialog
          open
          why={{
            availability: { kind: "needsSetup", extensionID: "voice", reasons: ["No key"] },
            https: null,
          }}
          onClose={onClose}
        />,
      );
    });

    const note = document.querySelector('[data-testid="voice-unavailable"]');
    expect(note?.textContent).toContain("No key");
    // Core no longer carries a vendor recommendation or its setup offer (#41174).
    expect(document.querySelector('[data-testid="speech-setup-offer"]')).toBeNull();
    expect(document.querySelector('[data-testid="speech-setup-other-service"]')).toBeNull();

    const settings = [...document.querySelectorAll("button")].find((b) =>
      /settings/i.test(b.textContent ?? ""),
    ) as HTMLButtonElement | undefined;
    expect(settings).toBeTruthy();
    await act(async () => {
      settings!.click();
    });

    expect(onClose).toHaveBeenCalledOnce();
    expect(window.location.pathname + window.location.search).toContain("/settings?tab=integrations");
  });
});
