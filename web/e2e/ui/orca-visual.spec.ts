// An HTML page an agent shows in an Orca chat (#41194), as the node serves it (spec/fixtures/orca-visual/served.html,
// which the node's own test writes): in light and dark the page takes the app's colors, what its script draws too, and
// every word on it can be read. A page that can't be read says so under its title. Real Chromium: the page runs in the
// app's own sandbox. ORCA_VISUAL_SHOTS=<dir> also writes the screenshots for review.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_ID, AT, MACHINE, expect, test } from "./fixtures/mock-hub";

const served = readFileSync(join(import.meta.dirname, "../../../spec/fixtures/orca-visual/served.html"));
const shots = process.env.ORCA_VISUAL_SHOTS;
const items = `/sessions/${MACHINE.id}/${AGENT_ID}/items`;
const pageOf = `${items}/a1%231/visualization`;

const ITEMS = [
  { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Which region is slow this week?", ts: AT },
  { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Europe is: its p95 rose from 301 ms to 412 ms since Monday, over the 300 ms target. The other regions are steady.", ts: AT },
  { id: "a1#1", seq: 2, role: "assistant", kind: "visualization", visualization: { path: "latency-by-region.html", title: "Latency by region" }, ts: AT },
];

// what the hub answers for a page that is gone, and while Orca is not running (server rpc-errors.orca_away_page)
const REFUSALS = {
  gone: { status: 404, body: { error: "Not found", code: "not_found" }, says: "This visualization couldn't be loaded" },
  away: { status: 409, body: { error: "Orca isn’t running on that computer. Open Orca there to see this page.", code: "runtime_away", reason: "orca_away_page" }, says: "Open Orca there to see this page." },
};

const chat = (page: { status?: number; body: unknown; contentType?: string }) => ({ path }: { path: string }) => {
  if (path === items) return { body: { items: ITEMS, has_more: false } };
  return path === pageOf ? page : undefined;
};

for (const theme of ["light", "dark"] as const) {
  for (const width of [1440, 390]) {
    test(`an Orca chat's page takes the app's colors, ${theme} at ${width}`, async ({ openApp }) => {
      const page = await openApp({ path: `/s/${MACHINE.id}/${AGENT_ID}`, theme, viewport: { width, height: 1000 }, api: chat({ body: served, contentType: "text/html; charset=utf-8" }) });
      const card = page.locator("[data-visualization]");
      await expect(card).toHaveAttribute("data-visualization-state", "running", { timeout: 15_000 });
      await expect(card).toContainText("Latency by region");
      const frame = page.frameLocator("[data-visualization] iframe");
      await expect(frame.locator("#days polyline")).toHaveCount(2);
      const app = await card.evaluate((el) => {
        const root = getComputedStyle(document.documentElement);
        const token = (name: string) => root.getPropertyValue(name).trim();
        return { surface: getComputedStyle(el).backgroundColor, ink: token("--ink"), series: [token("--series-1"), token("--series-2")] };
      });
      const drawn = await frame.locator("body").evaluate((body) => {
        const rgb = (color: string) => (color.match(/[\d.]+/g) ?? []).map(Number);
        const luminance = (color: string) => {
          const [r, g, b] = rgb(color).map((v) => { const c = v / 255; return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; });
          return 0.2126 * r + 0.7152 * g + 0.0722 * b;
        };
        const behind = (el: Element | null): string => {
          for (let x = el; x; x = x.parentElement) { const c = getComputedStyle(x).backgroundColor; if (rgb(c)[3] !== 0) return c; }
          return "rgb(255, 255, 255)";
        };
        const words = [...body.querySelectorAll("*")].filter((el) => el.localName !== "style" && [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent!.trim()));
        const contrast = words.map((el) => {
          const css = getComputedStyle(el);
          const [a, b] = [luminance(el.namespaceURI!.includes("svg") ? css.fill : css.color), luminance(behind(el))].sort((x, y) => y - x);
          return { text: el.textContent!.trim().slice(0, 40), ratio: (a + 0.05) / (b + 0.05) };
        });
        return {
          surface: getComputedStyle(body).backgroundColor,
          label: body.querySelector("#days text:last-of-type")!.getAttribute("fill"),
          lines: [...body.querySelectorAll("#days polyline")].map((el) => el.getAttribute("stroke")),
          picture: (body.querySelector("img") as HTMLImageElement).naturalWidth,
          words: contrast.length,
          faint: contrast.filter((c) => c.ratio < 4.5),
        };
      });
      expect(drawn.surface).toBe(app.surface); // no white box in the dark
      expect(drawn.label).toBe(app.ink); // drawn by the page's script, which asked for --foreground
      expect(drawn.lines).toEqual(app.series);
      expect(drawn.picture).toBe(96);
      expect(drawn.words).toBeGreaterThan(20);
      expect(drawn.faint).toEqual([]);
      await expect(page.getByText("::orca-visual")).toHaveCount(0);
      if (shots) await page.screenshot({ path: join(shots, `${theme}-${width}.png`) });
    });
  }

  for (const [why, { says, ...refusal }] of Object.entries(REFUSALS)) {
    test(`a page that can't be read (${why}) keeps its title and offers Retry, ${theme}`, async ({ openApp, baseURL }) => {
      test.info().annotations.push({ type: `expected-http-${refusal.status}`, description: `${baseURL}/api/v1${pageOf}` });
      const page = await openApp({ path: `/s/${MACHINE.id}/${AGENT_ID}`, theme, viewport: { width: 1440, height: 700 }, api: chat(refusal) });
      const card = page.locator("[data-visualization]");
      await expect(card).toHaveAttribute("data-visualization-state", "failed", { timeout: 15_000 });
      await expect(card).toContainText("Latency by region");
      await expect(card).toContainText(says);
      await expect(card.getByRole("button", { name: "Retry" })).toBeVisible();
      if (shots) await page.screenshot({ path: join(shots, `${theme}-${why}.png`) });
    });
  }
}
