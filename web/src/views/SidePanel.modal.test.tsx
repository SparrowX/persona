// @vitest-environment jsdom
// The narrow side panel is a fixed overlay over the page: for the keyboard it is a modal dialog. Opening moves focus to
// its first control, Tab and Shift+Tab wrap among its controls, focus that escapes is pulled back, content changes keep
// focus inside, and Escape returns focus to the opener (or a phone-safe visible page control when it is gone). The
// desktop column stays non-modal; <main> inert is owned by App together with the drawer.
import { act, useState, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Panel } from "../lib/panel";
import { SidePanel } from "./shell/overlays/SidePanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const PANEL: Panel = { kind: "files", mid: "m1", sid: "s1", cwd: "/work" };

let host: HTMLDivElement;
let root: Root;
let opener: HTMLButtonElement;
let outside: HTMLButtonElement;

function Harness({
  narrow = true,
  panel = PANEL,
  onClose,
  getOpener,
  renderPanel,
  main,
}: {
  narrow?: boolean;
  panel?: Panel;
  onClose: () => void;
  getOpener?: () => Element | null;
  renderPanel?: (panel: Panel) => ReactNode;
  main?: ReactNode;
}) {
  const [open, setOpen] = useState(true);
  return (
    <div data-app-shell>
      <main>{main ?? <button type="button">Main action</button>}</main>
      <SidePanel
        deps={{
          panel: open ? panel : null,
          narrow,
          maximized: false,
          canGoBack: false,
          isPhone: true,
          getOpener: getOpener ?? (() => opener),
          closePanel: () => {
            onClose();
            setOpen(false);
          },
          closeOnBack: false,
          room: 1200,
          readStoredWidth: () => 600,
          renderPanel: (p) =>
            renderPanel ? renderPanel(p) : (
              <div>
                <button type="button">First action</button>
                <input aria-label="Note" />
                <button type="button">Last action</button>
              </div>
            ),
        }}
      />
    </div>
  );
}

const aside = () => host.querySelector<HTMLElement>('aside[data-side-panel]');
const controls = () => [...aside()!.querySelectorAll<HTMLElement>("button:not([disabled]), input:not([disabled])")];
const main = () => host.querySelector<HTMLElement>("main")!;

function key(key: string, shiftKey = false): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, shiftKey, bubbles: true, cancelable: true });
  act(() => void (document.activeElement ?? document.body).dispatchEvent(event));
  return event;
}

beforeEach(() => {
  // jsdom lays nothing out; make the shared focusable query treat shown controls as laid out, keeping Tailwind's
  // `hidden` controls hidden as the narrow layout does.
  vi.spyOn(Element.prototype, "getClientRects").mockImplementation(function (this: Element) {
    return (this.matches(".hidden") ? [] : [{}]) as unknown as DOMRectList;
  });
  opener = document.createElement("button");
  opener.textContent = "Open";
  outside = document.createElement("button");
  outside.textContent = "Outside";
  document.body.append(opener, outside);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  opener.focus();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  opener.remove();
  outside.remove();
  vi.restoreAllMocks();
});

describe("narrow side panel modal focus", () => {
  it("is a modal dialog, focuses its first control and traps both Tab directions", () => {
    act(() => root.render(<Harness onClose={vi.fn()} />));
    const el = aside()!;
    expect(el.getAttribute("role")).toBe("dialog");
    expect(el.getAttribute("aria-modal")).toBe("true");
    const list = controls();
    expect(list.length).toBeGreaterThanOrEqual(3);
    expect(document.activeElement).toBe(list[0]);

    // Focus that escapes the panel is pulled back inside.
    outside.focus();
    expect(aside()!.contains(document.activeElement)).toBe(true);

    // Tab on the last control wraps to the first, and Shift+Tab on the first wraps to the last.
    list[list.length - 1]!.focus();
    expect(key("Tab").defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(list[0]);
    expect(key("Tab", true).defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(list[list.length - 1]);
    // In the middle the browser's own order is already right.
    expect(key("Tab", true).defaultPrevented).toBe(false);
  });

  it("closes on Escape and gives focus back to the opener", () => {
    const onClose = vi.fn();
    act(() => root.render(<Harness onClose={onClose} />));
    expect(document.activeElement).toBe(controls()[0]);
    const esc = key("Escape");
    expect(esc.defaultPrevented).toBe(true);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(aside()).toBeNull();
    expect(document.activeElement).toBe(opener);
  });

  it("keeps Escape working when an earlier dialog (the narrow sidebar drawer) is still in the document", () => {
    const drawer = document.createElement("div");
    drawer.setAttribute("role", "dialog");
    drawer.setAttribute("aria-modal", "true");
    drawer.setAttribute("aria-label", "Sidebar");
    host.before(drawer);
    try {
      const onClose = vi.fn();
      act(() => root.render(<Harness onClose={onClose} />));
      key("Escape");
      expect(onClose).toHaveBeenCalledTimes(1);
      expect(aside()).toBeNull();
    } finally {
      drawer.remove();
    }
  });

  it("still defers Escape to a dialog or menu portaled above the panel", () => {
    const onClose = vi.fn();
    act(() => root.render(<Harness onClose={onClose} />));
    const dialog = document.createElement("div");
    dialog.setAttribute("role", "dialog");
    dialog.setAttribute("aria-modal", "true");
    dialog.tabIndex = -1;
    dialog.innerHTML = "<button type='button'>Above</button>";
    document.body.append(dialog);
    try {
      controls()[0]!.focus();
      key("Escape");
      expect(onClose).not.toHaveBeenCalled();
      expect(aside()).not.toBeNull();
    } finally {
      dialog.remove();
    }
  });

  it("moves focus to the new first control when a panel change unmounts the focused control", async () => {
    const A: Panel = { ...PANEL, cwd: "/work/a" };
    const B: Panel = { ...PANEL, cwd: "/work/b" };
    const renderPanel = (p: Panel) =>
      p.kind === "files" && p.cwd === "/work/a" ? <button type="button">Alpha action</button> : <button type="button">Beta action</button>;
    act(() => root.render(<Harness panel={A} onClose={vi.fn()} renderPanel={renderPanel} />));
    expect(document.activeElement?.textContent).toBe("Alpha action");
    await act(async () => {
      root.render(<Harness panel={B} onClose={vi.fn()} renderPanel={renderPanel} />);
      await Promise.resolve();
    });
    expect(aside()).not.toBeNull();
    expect(document.activeElement?.textContent).toBe("Beta action");
  });

  it("keeps an outside SearchableSelect popover or listbox focused while it is open", () => {
    act(() => root.render(<Harness onClose={vi.fn()} />));
    const popover = document.createElement("div");
    popover.setAttribute("data-searchable-select-popover", "");
    popover.innerHTML = '<button type="button" id="pick-option">Pick</button>';
    const listbox = document.createElement("div");
    listbox.setAttribute("role", "listbox");
    listbox.innerHTML = '<button type="button" id="list-option">Listed</button>';
    document.body.append(popover, listbox);
    try {
      const pick = popover.querySelector<HTMLButtonElement>("#pick-option")!;
      const listed = listbox.querySelector<HTMLButtonElement>("#list-option")!;
      pick.focus();
      expect(document.activeElement).toBe(pick);
      listed.focus();
      expect(document.activeElement).toBe(listed);
    } finally {
      popover.remove();
      listbox.remove();
    }
  });

  it("when the phone opener is gone, falls back past hidden and text controls to a visible non-text control", () => {
    const gone = document.createElement("button");
    gone.textContent = "Gone";
    document.body.append(gone);
    try {
      const content = (
        <>
          <button type="button" className="hidden">Hidden action</button>
          <input aria-label="Search" type="search" />
          <button type="button" id="visible-page-action">Visible page action</button>
        </>
      );
      act(() => root.render(<Harness onClose={vi.fn()} getOpener={() => gone} main={content} />));
      gone.remove();
      key("Escape");
      expect(aside()).toBeNull();
      expect(document.activeElement).toBe(host.querySelector("#visible-page-action"));
    } finally {
      gone.remove();
    }
  });

  it("when the page has no usable control, focuses <main> with a temporary tabindex that is removed on blur", () => {
    act(() => root.render(
      <Harness onClose={vi.fn()} getOpener={() => null} main={<button type="button" className="hidden">Hidden action</button>} />,
    ));
    key("Escape");
    expect(aside()).toBeNull();
    expect(document.activeElement).toBe(main());
    expect(main().getAttribute("tabindex")).toBe("-1");
    act(() => main().blur());
    expect(main().hasAttribute("tabindex")).toBe(false);
  });

  it("keeps the desktop column non-modal: no dialog semantics, no trap and no focus steal", () => {
    act(() => root.render(<Harness narrow={false} onClose={vi.fn()} />));
    const el = aside()!;
    expect(el.getAttribute("role")).toBeNull();
    expect(el.getAttribute("aria-modal")).toBeNull();
    expect(document.activeElement).toBe(opener);
    const list = controls();
    list[list.length - 1]!.focus();
    expect(key("Tab").defaultPrevented).toBe(false);
    outside.focus();
    expect(document.activeElement).toBe(outside);
  });
});
