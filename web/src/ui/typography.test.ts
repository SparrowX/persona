// @vitest-environment node
import { readFileSync } from "node:fs";
import { parse } from "postcss";
import { expect, it } from "vitest";

const css = parse(readFileSync("src/styles.css", "utf8"));
const mono = [".font-mono", "code", "pre", "kbd", "samp", ".state-tally > span"];

function properties(selector: string) {
  const values: Record<string, string> = {};
  css.walkRules(rule => {
    if (rule.selectors.includes(selector)) rule.walkDecls(decl => { values[decl.prop] = decl.value; });
  });
  return values;
}

it("keeps Inter variants out of code and preserves tabular digits", () => {
  expect(properties("body")).toMatchObject({
    "font-optical-sizing": "auto",
    "font-kerning": "normal",
    "font-feature-settings": '"cv02", "cv03", "cv04", "cv05", "cv11"',
  });
  expect(properties("body")["text-rendering"]).toBeUndefined();
  for (const selector of mono) {
    expect(properties(selector)["font-feature-settings"]).toBe('"liga" 0, "calt" 0');
  }
  expect(properties(".state-tally > span")["font-variant-numeric"]).toBe("tabular-nums");
});

it("lets tracking utilities override the default monospace spacing", () => {
  for (const selector of mono) {
    expect(properties(selector)["letter-spacing"]).toBe("normal");
    css.walkRules(rule => {
      if (!rule.selectors.includes(selector)) return;
      rule.walkDecls("letter-spacing", () => {
        expect(rule.parent).toMatchObject({ type: "atrule", name: "layer", params: "components" });
      });
    });
  }
});

it("relaxes tracking and leading from the largest prose heading to body copy", () => {
  const steps = [" h1", " h2", " h3", " h4", ""].map(suffix => {
    const rule = properties(".prose-j" + suffix);
    return [rule["letter-spacing"], rule["line-height"]];
  });
  expect(steps).toEqual([["-.025em", "1.2"], ["-.02em", "1.25"], ["-.015em", "1.3"], ["-.01em", "1.35"], ["-.01em", "1.7"]]);
});
