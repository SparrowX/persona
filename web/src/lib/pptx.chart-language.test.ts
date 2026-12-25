import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { chartSVG, type Chart } from "./pptx";

// A slide chart writes its large axis values in the interface language, not always with Chinese units (#40546).

const chart = (top: number): Chart => ({ kind: "col", cats: ["a", "b"], series: [{ name: "s", values: [top / 2, top], color: "#000000" }] });
/** The texts a chart draws (axis ticks, categories, legend), each with its `x` and anchor. */
const texts = (svg: string) => [...svg.matchAll(/<text x="([\d.]+)"[^>]*text-anchor="(\w+)"[^>]*>([^<]*)<\/text>/g)].map((m) => ({ x: Number(m[1]), anchor: m[2], text: m[3] }));
const words = (svg: string) => texts(svg).map((t) => t.text);

/** The interface in `lang` on a system set to `system`. */
async function use(lang: string, system: string) {
  vi.spyOn(navigator, "languages", "get").mockReturnValue([system]);
  await initI18n(lang);
}

describe("a slide chart's axis values", () => {
  afterEach(async () => {
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  it("are in English when the interface is English", async () => {
    await use("en", "en-US");
    expect(words(chartSVG(chart(40000), 400, 300))).toContain("40K");
    const large = words(chartSVG(chart(400_000_000), 400, 300));
    expect(large).toContain("400M");
    expect(large.join(" ")).not.toMatch(/[万亿億]/);
  });

  it("stay in English on a Chinese system when the interface is English", async () => {
    await use("en", "zh-CN");
    expect(words(chartSVG(chart(40000), 400, 300))).toContain("40K");
  });

  it("keep Chinese units when the interface is Chinese", async () => {
    await use("zh-Hans", "zh-CN");
    expect(words(chartSVG(chart(40000), 400, 300))).toContain("4万");
    expect(words(chartSVG(chart(400_000_000), 400, 300))).toContain("4亿");
  });

  it("use Japanese units when the interface is Japanese", async () => {
    await use("ja", "ja-JP");
    expect(words(chartSVG(chart(400_000_000), 400, 300))).toContain("4億");
  });

  it("leave room for the longest value, which need not be the first or the last", async () => {
    await use("en", "en-US");
    // 0, 500M, 1B: the middle one is longer than both ends
    const svg = chartSVG(chart(1_000_000_000), 300, 200);
    const ticks = texts(svg).filter((t) => t.anchor === "end");
    expect(ticks.map((t) => t.text)).toEqual(["0", "500M", "1B"]);
    // the labels end 6 px left of the plot; 7 px a character, as the margin is worked out
    for (const t of ticks) expect(t.x - t.text.length * 7).toBeGreaterThanOrEqual(0);
  });
});
