// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { t } from "../../i18n";
import { KBStatsSummary } from "./KBStatsSummary";
import type { KBStats } from "./kb-stats";

(globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function render(stats: KBStats): string {
  act(() => root.render(<KBStatsSummary stats={stats} />));
  return host.textContent ?? "";
}

describe("Knowledge overview count display", () => {
  it("shows counting instead of zero before the first snapshot is ready", () => {
    const text = render({ entries: { total: 0 }, counts_ready: false, counts_pending: true });
    expect(text).toContain(t("overview-morning.kb_counting"));
    expect(text).not.toContain("0");
  });

  it("shows a genuine zero when the snapshot is ready", () => {
    const text = render({ entries: { total: 0 }, counts_ready: true, counts_pending: false });
    expect(text).toContain(t("overview-morning.kb_total", { count: 0 }));
    expect(text).not.toContain(t("overview-morning.kb_counting"));
  });

  it("treats a legacy response without state fields as ready", () => {
    const text = render({ entries: { total: 0 } });
    expect(text).toContain(t("overview-morning.kb_total", { count: 0 }));
    expect(text).not.toContain(t("overview-morning.kb_counting"));
  });
});
