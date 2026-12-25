// @vitest-environment jsdom
// Settings › Agents › Agent preferences › "Default Agent view" (#40706): Chat by default, Terminal on request,
// kept by this browser.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../../i18n";
import { AGENT_DEFAULT_VIEW_KEY, agentDefaultView } from "../../lib/agent-default-view";
import { setAgentDefaultView } from "../../lib/agent-default-view-write";
import { AgentDefaultViewRow } from "./AgentDefaultViewSetting";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<AgentDefaultViewRow />));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setAgentDefaultView("chat");
  localStorage.clear();
});

const radio = (label: string) => [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent === label)!;

describe("Default Agent view", () => {
  it("defaults to Chat on a fresh browser with localized label and hint", () => {
    expect(host.querySelector('[data-settings-row="agent-default-view"]')).not.toBeNull();
    expect(host.textContent).toContain(t("settings-agentview.label"));
    expect(host.textContent).toContain(t("settings-agentview.hint"));
    expect(host.querySelector('[role="radiogroup"]')?.getAttribute("aria-label")).toBe(t("settings-agentview.label"));
    expect(radio(t("settings-agentview.chat")).getAttribute("aria-checked")).toBe("true");
    expect(radio(t("settings-agentview.term")).getAttribute("aria-checked")).toBe("false");
    expect(agentDefaultView()).toBe("chat");
  });

  it("switches to Terminal and back to Chat, keeping storage minimal", () => {
    act(() => radio(t("settings-agentview.term")).click());
    expect(agentDefaultView()).toBe("term");
    expect(localStorage.getItem(AGENT_DEFAULT_VIEW_KEY)).toBe("term");
    expect(radio(t("settings-agentview.term")).getAttribute("aria-checked")).toBe("true");
    act(() => radio(t("settings-agentview.chat")).click());
    expect(agentDefaultView()).toBe("chat");
    expect(localStorage.getItem(AGENT_DEFAULT_VIEW_KEY)).toBeNull();
    expect(radio(t("settings-agentview.chat")).getAttribute("aria-checked")).toBe("true");
  });

  it("follows changes made in another tab via storage event", () => {
    act(() => {
      localStorage.setItem(AGENT_DEFAULT_VIEW_KEY, "term");
      window.dispatchEvent(new StorageEvent("storage", { key: AGENT_DEFAULT_VIEW_KEY }));
    });
    expect(radio(t("settings-agentview.term")).getAttribute("aria-checked")).toBe("true");
  });

  it.each(["en", "zh-Hans", "ja"] as const)("ships localized copy in %s", async (lang) => {
    await initI18n(lang);
    act(() => root.render(<AgentDefaultViewRow />));
    for (const key of ["settings-agentview.label", "settings-agentview.hint", "settings-agentview.chat", "settings-agentview.term"]) {
      expect(t(key)).not.toBe(key);
      expect(host.textContent).toContain(t(key));
    }
  });
});
