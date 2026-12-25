// Declarative L4 DOM geometry and keyboard focus-reachability invariants for Web UI specs
// (docs/review/ux-invariants.md: U6 and the cross-client layout/focus rules). Every assertion is measured from the
// real browser layout and document.activeElement, never from a screenshot baseline. Synthetic negative DOM checks for
// the helpers live in ../layout-focus-invariants.spec.ts so a vacuous helper cannot pass green.
import { expect, type Locator, type Page } from "@playwright/test";

export type GeometryViolationKind =
  | "overflow"
  | "clipped"
  | "overlap"
  | "zero-hit-target"
  | "unbounded-hit-target"
  | "missing-selector"
  | "hidden-selector";

export interface GeometryOptions {
  /** Scope in which primary controls are collected (default: document.body). */
  root?: string;
  /** Selector for primary interactive controls (default: standard visible controls). */
  controls?: string;
  /** Containers whose own scrollWidth must not exceed clientWidth (documentElement is always checked). */
  overflowContainers?: string[];
  /** Containers in which visible interactive controls must not have overlapping bounding boxes. */
  overlapContainers?: string[];
  /** Selectors for elements intentionally outside these checks (e.g. overlay backdrops). */
  ignore?: string[];
  /** Pixel tolerance for overflow, clipping and overlap edges (default: 1). */
  tolerancePx?: number;
  /** Inclusive lower bound for a rendered hit target (default: 1). */
  minHitWidth?: number;
  minHitHeight?: number;
  /** Fail when fewer rendered controls were examined than this (anti-vacuity, default: 1). */
  minControls?: number;
  /** Fail when fewer bounding-box pairs were examined in overlap containers than this (default: 0). */
  minOverlapPairs?: number;
}

export interface GeometryViolation {
  kind: GeometryViolationKind;
  detail: string;
}

export interface GeometryReport {
  viewport: { width: number; height: number };
  checkedControls: number;
  checkedOverflowContainers: number;
  checkedOverlapContainers: number;
  checkedOverlapPairs: number;
  violations: GeometryViolation[];
}

export interface FocusSnapshot {
  present: boolean;
  tag: string;
  id: string;
  role: string;
  label: string;
  inRoot: boolean;
  inert: boolean;
  ariaHidden: boolean;
  visible: boolean;
  focusVisible: boolean;
  focusRing: boolean;
  focusRingApplicable: boolean;
  outline: string;
  boxShadow: string;
  width: number;
  height: number;
  matches: string[];
}

export const DEFAULT_CONTROL_SELECTOR = [
  "button",
  "a[href]",
  "input:not([type=hidden])",
  "select",
  "textarea",
  "summary",
  '[role="button"]',
  '[role="link"]',
  '[role="menuitem"]',
  '[role="menuitemradio"]',
  '[role="menuitemcheckbox"]',
  '[role="tab"]',
  '[role="checkbox"]',
  '[role="radio"]',
  '[role="switch"]',
  '[role="combobox"]',
  '[role="textbox"]',
  '[contenteditable="true"]',
].join(", ");

function geometryReportInPage(options: GeometryOptions): GeometryReport {
  const tolerance = options.tolerancePx ?? 1;
  const minHitWidth = options.minHitWidth ?? 1;
  const minHitHeight = options.minHitHeight ?? 1;
  const viewport = { width: window.innerWidth, height: window.innerHeight };
  const violations: GeometryViolation[] = [];
  const root = options.root ? document.querySelector<HTMLElement>(options.root) : document.body;
  if (!root) {
    return {
      viewport,
      checkedControls: 0,
      checkedOverflowContainers: 0,
      checkedOverlapContainers: 0,
      checkedOverlapPairs: 0,
      violations: [{ kind: "missing-selector", detail: `missing root ${options.root}` }],
    };
  }
  const controlSelector = options.controls ?? "";
  const ignore = options.ignore ?? [];
  const ignored = (el: Element) =>
    ignore.some((selector) => {
      try {
        return el.matches(selector) || Boolean(el.closest(selector));
      } catch {
        return false;
      }
    });
  const labelOf = (el: Element) => {
    const tag = el.tagName.toLowerCase();
    const id = el.id ? `#${el.id}` : "";
    const testId = el.getAttribute("data-testid");
    const aria = el.getAttribute("aria-label");
    const text = (el.textContent ?? "").trim().replace(/\s+/g, " ").slice(0, 36);
    const marker = testId ? `[data-testid="${testId}"]` : "";
    return `${tag}${id}${marker}${aria ? ` "${aria}"` : text ? ` "${text}"` : ""}`;
  };
  const styleVisible = (el: Element) => {
    if (el.closest("[hidden], .sr-only, [data-geometry-ignore]")) return false;
    let node: Element | null = el;
    while (node) {
      const cs = getComputedStyle(node);
      if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse") return false;
      if (Number.parseFloat(cs.opacity) === 0) return false;
      node = node.parentElement;
    }
    return true;
  };
  const intersectsViewport = (rect: DOMRect) =>
    rect.width > 0 && rect.height > 0 && rect.right > 0 && rect.bottom > 0 && rect.left < viewport.width && rect.top < viewport.height;
  const controlSet = new Set<Element>();
  for (const el of root.querySelectorAll(controlSelector)) if (!ignored(el)) controlSet.add(el);
  let checkedControls = 0;

  // 1. Horizontal overflow on the document and declared containers.
  let checkedOverflowContainers = 0;
  if (document.documentElement.scrollWidth > document.documentElement.clientWidth + tolerance) {
    violations.push({
      kind: "overflow",
      detail: `documentElement scrollWidth=${document.documentElement.scrollWidth} > clientWidth=${document.documentElement.clientWidth}`,
    });
  }
  checkedOverflowContainers++;
  for (const selector of options.overflowContainers ?? []) {
    let matches: Element[];
    try {
      matches = [...document.querySelectorAll(selector)];
    } catch {
      violations.push({ kind: "missing-selector", detail: `invalid overflow selector ${selector}` });
      continue;
    }
    const visibleMatches = matches.filter((match) => styleVisible(match));
    if (visibleMatches.length === 0) {
      violations.push({
        kind: matches.length === 0 ? "missing-selector" : "hidden-selector",
        detail: matches.length === 0
          ? `missing overflow container ${selector}`
          : `overflow container ${selector} matched only hidden elements (${matches.length} matched, none visible)`,
      });
      continue;
    }
    for (const match of visibleMatches) {
      const el = match as HTMLElement;
      checkedOverflowContainers++;
      if (el.scrollWidth > el.clientWidth + tolerance) {
        violations.push({
          kind: "overflow",
          detail: `${selector} (${labelOf(el)}) scrollWidth=${el.scrollWidth} > clientWidth=${el.clientWidth}`,
        });
        // The selector can match many rows; one report per selector keeps the output readable.
        break;
      }
    }
  }

  // 2. Hit targets and clipping of rendered controls that intersect the viewport.
  for (const el of controlSet) {
    if (ignored(el) || !styleVisible(el)) continue;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) {
      violations.push({
        kind: "zero-hit-target",
        detail: `${labelOf(el)} has zero-size box ${Math.round(rect.width)}x${Math.round(rect.height)}`,
      });
      continue;
    }
    if (rect.width > viewport.width + tolerance || rect.height > viewport.height + tolerance) {
      violations.push({
        kind: "unbounded-hit-target",
        detail: `${labelOf(el)} ${Math.round(rect.width)}x${Math.round(rect.height)} exceeds viewport ${viewport.width}x${viewport.height}`,
      });
    }
    if (rect.width < minHitWidth || rect.height < minHitHeight) {
      // Small but non-zero targets are reported under the zero/unbounded families only when below the declared minimum.
      violations.push({
        kind: "zero-hit-target",
        detail: `${labelOf(el)} ${Math.round(rect.width)}x${Math.round(rect.height)} is below minimum ${minHitWidth}x${minHitHeight}`,
      });
    }
    if (!intersectsViewport(rect)) continue;
    checkedControls++;
    const outside: string[] = [];
    const compare = (side: "left" | "right" | "top" | "bottom", value: number, limit: number, source: string) => {
      const beyond = side === "left" || side === "top" ? value < limit - tolerance : value > limit + tolerance;
      if (!beyond) return;
      const marker = side === "left" || side === "top" ? "<" : ">";
      outside.push(`${side} ${Math.round(value)} ${marker} ${Math.round(limit)}${source === "viewport" ? "" : ` at ${source}`}`);
    };
    const selfPosition = getComputedStyle(el).position;
    // Tightest scrollport edge contributed by a scrollable ancestor closer to the control (null when none).
    let innerScrollLeft: number | null = null;
    let innerScrollRight: number | null = null;
    let innerScrollTop: number | null = null;
    let innerScrollBottom: number | null = null;
    if (selfPosition !== "fixed") {
      let node: Element | null = el.parentElement;
      while (node && node !== document.documentElement) {
        const cs = getComputedStyle(node);
        const clipsPaint = cs.clipPath !== "none" || /paint|strict|content/.test(cs.contain);
        const clipsX = cs.overflowX !== "visible" || clipsPaint;
        const clipsY = cs.overflowY !== "visible" || clipsPaint;
        const scrollX = cs.overflowX === "auto" || cs.overflowX === "scroll";
        const scrollY = cs.overflowY === "auto" || cs.overflowY === "scroll";
        if (clipsX || clipsY) {
          const box = node.getBoundingClientRect();
          const innerLeft = box.left + (node as HTMLElement).clientLeft;
          const innerTop = box.top + (node as HTMLElement).clientTop;
          const innerRight = innerLeft + (node as HTMLElement).clientWidth;
          const innerBottom = innerTop + (node as HTMLElement).clientHeight;
          const source = labelOf(node);
          // Each ancestor is evaluated on its own axis. An auto/scroll overflow makes this ancestor's own clip
          // edge scroll-reachable; a hidden/clip/paint ancestor is still checked even inside a scroll region,
          // skipping only edges already bounded by a closer scrollport inside this ancestor.
          if (clipsX) {
            if (scrollX) {
              innerScrollLeft = innerScrollLeft === null ? innerLeft : Math.max(innerScrollLeft, innerLeft);
              innerScrollRight = innerScrollRight === null ? innerRight : Math.min(innerScrollRight, innerRight);
            } else {
              if (innerScrollLeft === null || innerScrollLeft < innerLeft - tolerance) compare("left", rect.left, innerLeft, source);
              if (innerScrollRight === null || innerScrollRight > innerRight + tolerance) compare("right", rect.right, innerRight, source);
            }
          }
          if (clipsY) {
            if (scrollY) {
              innerScrollTop = innerScrollTop === null ? innerTop : Math.max(innerScrollTop, innerTop);
              innerScrollBottom = innerScrollBottom === null ? innerBottom : Math.min(innerScrollBottom, innerBottom);
            } else {
              if (innerScrollTop === null || innerScrollTop < innerTop - tolerance) compare("top", rect.top, innerTop, source);
              if (innerScrollBottom === null || innerScrollBottom > innerBottom + tolerance) compare("bottom", rect.bottom, innerBottom, source);
            }
          }
        }
        node = node.parentElement;
      }
    }
    // Viewport edges stay strict unless a scrollable ancestor on the same axis can scroll the control into view.
    if (innerScrollLeft === null) {
      compare("left", rect.left, 0, "viewport");
    }
    if (innerScrollRight === null) {
      compare("right", rect.right, viewport.width, "viewport");
    }
    if (innerScrollTop === null) {
      compare("top", rect.top, 0, "viewport");
    }
    if (innerScrollBottom === null) {
      compare("bottom", rect.bottom, viewport.height, "viewport");
    }
    if (outside.length > 0) {
      violations.push({ kind: "clipped", detail: `${labelOf(el)} clipped (${outside.join(", ")})` });
    }
  }

  // 3. Bounding-box overlap among visible controls inside declared sibling/group containers.
  let checkedOverlapContainers = 0;
  let checkedOverlapPairs = 0;
  for (const selector of options.overlapContainers ?? []) {
    let containers: Element[];
    try {
      containers = [...document.querySelectorAll(selector)];
    } catch {
      violations.push({ kind: "missing-selector", detail: `invalid overlap selector ${selector}` });
      continue;
    }
    const visibleContainers = containers.filter((container) => styleVisible(container));
    if (visibleContainers.length === 0) {
      violations.push({
        kind: containers.length === 0 ? "missing-selector" : "hidden-selector",
        detail: containers.length === 0
          ? `missing overlap container ${selector}`
          : `overlap container ${selector} matched only hidden elements (${containers.length} matched, none visible)`,
      });
      continue;
    }
    for (const container of visibleContainers) {
      checkedOverlapContainers++;
      const local: { el: Element; rect: DOMRect }[] = [];
      for (const el of container.querySelectorAll(controlSelector)) {
        if (ignored(el) || !styleVisible(el)) continue;
        const rect = el.getBoundingClientRect();
        if (!intersectsViewport(rect)) continue;
        local.push({ el, rect });
      }
      // Drop controls nested inside another candidate: only peer controls are compared.
      const peers = local.filter((candidate) => !local.some((other) => other.el !== candidate.el && other.el.contains(candidate.el)));
      for (let i = 0; i < peers.length; i++) {
        for (let j = i + 1; j < peers.length; j++) {
          const a = peers[i]!;
          const b = peers[j]!;
          checkedOverlapPairs++;
          const overlapX = Math.min(a.rect.right, b.rect.right) - Math.max(a.rect.left, b.rect.left);
          const overlapY = Math.min(a.rect.bottom, b.rect.bottom) - Math.max(a.rect.top, b.rect.top);
          if (overlapX > tolerance && overlapY > tolerance) {
            violations.push({
              kind: "overlap",
              detail: `${labelOf(a.el)} and ${labelOf(b.el)} overlap ${Math.round(overlapX)}x${Math.round(overlapY)} in ${selector}`,
            });
          }
        }
      }
    }
  }

  return { viewport, checkedControls, checkedOverflowContainers, checkedOverlapContainers, checkedOverlapPairs, violations };
}

/** Measures the declarative geometry invariants without asserting, so negative self-checks can inspect the findings. */
export async function collectGeometryViolations(page: Page, options: GeometryOptions = {}): Promise<GeometryReport> {
  const resolved: GeometryOptions = { controls: DEFAULT_CONTROL_SELECTOR, ...options };
  return page.evaluate(geometryReportInPage, resolved);
}

/** Declarative L4 layout invariant: no unintended horizontal overflow, no clipped primary control, no overlapping
 *  sibling controls inside declared groups, and bounded non-zero hit targets. Anti-vacuous: requires checked elements. */
export async function expectLayoutInvariants(page: Page, options: GeometryOptions = {}): Promise<GeometryReport> {
  const report = await collectGeometryViolations(page, options);
  expect(report.violations, `Layout invariant violations: ${JSON.stringify(report.violations, null, 2)}`).toEqual([]);
  expect(report.checkedControls, "Layout invariant examined visible primary controls").toBeGreaterThanOrEqual(options.minControls ?? 1);
  expect(report.checkedOverflowContainers, "Layout invariant examined overflow containers").toBeGreaterThanOrEqual(1);
  if (options.overlapContainers?.length) {
    expect(report.checkedOverlapContainers, "Layout invariant examined overlap containers").toBeGreaterThanOrEqual(1);
  }
  expect(report.checkedOverlapPairs, "Layout invariant examined overlapping-control pairs").toBeGreaterThanOrEqual(options.minOverlapPairs ?? 0);
  return report;
}

interface FocusSnapshotOptions {
  root?: string;
  matchSelectors?: string[];
}

function focusSnapshotInPage(options: FocusSnapshotOptions): FocusSnapshot {
  const active = document.activeElement as HTMLElement | null;
  const base: FocusSnapshot = {
    present: false, tag: "", id: "", role: "", label: "", inRoot: false, inert: false,
    ariaHidden: false, visible: false, focusVisible: false, focusRing: false, focusRingApplicable: false,
    outline: "", boxShadow: "", width: 0, height: 0, matches: [],
  };
  if (!active || active === document.body || active === document.documentElement) return base;
  const rect = active.getBoundingClientRect();
  let visible = active.getClientRects().length > 0 && rect.width > 0 && rect.height > 0;
  for (let node: HTMLElement | null = active; node && visible; node = node.parentElement) {
    const cs = getComputedStyle(node);
    if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse" || Number.parseFloat(cs.opacity) === 0) {
      visible = false;
    }
  }
  const matches: string[] = [];
  for (const selector of options.matchSelectors ?? []) {
    try {
      if (active.matches(selector)) matches.push(selector);
    } catch {
      // Invalid selector is reported by the caller's locator resolution instead.
    }
  }
  const tag = active.tagName.toLowerCase();
  const cs = getComputedStyle(active);
  const parseAlpha = (token: string): number => {
    const value = token.trim();
    if (value.endsWith("%")) return (Number.parseFloat(value) || 0) / 100;
    return Number.parseFloat(value) || 0;
  };
  const colorAlpha = (raw: string): number => {
    const color = raw.trim().toLowerCase();
    if (!color) return 0;
    if (color === "transparent") return 0;
    const slash = /\/\s*(none|[0-9.]+%?)\s*\)/.exec(color);
    if (slash) {
      if (slash[1] === "none") return 0;
      return parseAlpha(slash[1]!);
    }
    const fn = /^(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(([^)]+)\)$/.exec(color);
    if (fn) {
      const parts = fn[1]!.split(",");
      return parts.length >= 4 ? parseAlpha(parts[3]!) : 1;
    }
    if (/^#[0-9a-f]{8}$/.test(color)) return Number.parseInt(color.slice(7, 9), 16) / 255;
    if (/^#[0-9a-f]{4}$/.test(color)) return Number.parseInt(color.slice(4, 5), 16) / 15;
    return 1;
  };
  const shadowVisible = (layer: string): boolean => {
    const lengths = [...layer.matchAll(/(-?\d*\.?\d+)px/g)].map((match) => Number.parseFloat(match[1]!));
    const [offsetX = 0, offsetY = 0, blur = 0, spread = 0] = lengths;
    const color = layer.replace(/(-?\d*\.?\d+)px/g, "").replace(/\binset\b/g, "").trim();
    const sized = blur > 0 || spread > 0 || offsetX !== 0 || offsetY !== 0;
    return sized && colorAlpha(color) > 0;
  };
  const outlineWidth = Number.parseFloat(cs.outlineWidth) || 0;
  const outlineVisible = cs.outlineStyle !== "none" && cs.outlineStyle !== "hidden" && outlineWidth > 0 && colorAlpha(cs.outlineColor) > 0;
  const shadowLayers = cs.boxShadow && cs.boxShadow !== "none" ? cs.boxShadow.split(/,(?![^(]*\))/) : [];
  const visibleShadow = shadowLayers.some(shadowVisible);
  // Only real text-entry controls may rely on the caret; checkboxes, radios, ranges, selects and buttons must draw a
  // visible outline or ring on keyboard focus.
  const textInputTypes = new Set(["text", "search", "email", "url", "tel", "password", "number"]);
  const inputType = tag === "input" ? (active.getAttribute("type") || "text").trim().toLowerCase() : "";
  const textEntry = (tag === "input" && textInputTypes.has(inputType)) || tag === "textarea" || active.isContentEditable;
  const focusRingApplicable = !textEntry;
  return {
    present: true,
    tag,
    id: active.id,
    role: active.getAttribute("role") ?? "",
    label: (active.getAttribute("aria-label") || active.textContent || "").trim().replace(/\s+/g, " ").slice(0, 60),
    inRoot: options.root ? Boolean(active.closest(options.root)) : true,
    inert: Boolean(active.closest("[inert]")),
    ariaHidden: Boolean(active.closest('[aria-hidden="true"]')),
    visible,
    focusVisible: active.matches(":focus-visible"),
    focusRing: outlineVisible || visibleShadow,
    focusRingApplicable,
    outline: `${cs.outlineStyle} ${cs.outlineWidth} ${cs.outlineColor}`,
    boxShadow: cs.boxShadow,
    width: rect.width,
    height: rect.height,
    matches,
  };
}

/** The active element as a serializable focus snapshot, including inert/hidden and :focus-visible state. */
export async function activeFocus(page: Page, options: FocusSnapshotOptions = {}): Promise<FocusSnapshot> {
  return page.evaluate(focusSnapshotInPage, options);
}

export interface FocusWalkOptions {
  direction?: "forward" | "backward";
  steps?: number;
  /** When set, focus is placed on this element before the first Tab press. */
  startSelector?: string;
  /** Root that must contain the focused element on every step (a modal dialog or a page region). */
  scope?: string;
  /** Selectors whose active matches are recorded on each step. */
  targets?: string[];
  /** Require :focus-visible on every step after the first Tab (default: true). */
  requireFocusVisible?: boolean;
  /** Require a visible outline/ring on every keyboard-focused non-text control (default: false). */
  requireFocusRing?: boolean;
  /** Stop walking when a Tab press leaves the page's document (document.activeElement becomes body). */
  stopWhenMissing?: boolean;
}

export interface FocusWalkStep {
  step: number;
  snapshot: FocusSnapshot;
}

/** Presses Tab or Shift+Tab repeatedly and records document.activeElement after every press. */
export async function walkTabFocus(page: Page, options: FocusWalkOptions = {}): Promise<FocusWalkStep[]> {
  const direction = options.direction ?? "forward";
  const steps = options.steps ?? 12;
  if (options.startSelector) {
    const start = page.locator(options.startSelector).first();
    await expect(start, `focus walk start ${options.startSelector}`).toBeVisible();
    await start.focus();
  }
  const logs: FocusWalkStep[] = [];
  const requireFocusVisible = options.requireFocusVisible ?? true;
  const requireFocusRing = options.requireFocusRing ?? false;
  for (let step = 1; step <= steps; step++) {
    await page.keyboard.press(direction === "backward" ? "Shift+Tab" : "Tab");
    const snapshot = await activeFocus(page, { root: options.scope, matchSelectors: options.targets });
    if (requireFocusVisible && snapshot.present) {
      expect(snapshot.focusVisible, `Tab step ${step}: keyboard-focused ${snapshot.tag} "${snapshot.label}" lacks :focus-visible`).toBe(true);
    }
    if (requireFocusRing && snapshot.present && snapshot.focusRingApplicable) {
      expect(
        snapshot.focusRing,
        `Tab step ${step}: keyboard-focused ${snapshot.tag} "${snapshot.label}" shows no focus ring (outline=${snapshot.outline}, box-shadow=${snapshot.boxShadow})`,
      ).toBe(true);
    }
    logs.push({ step, snapshot });
    if (options.stopWhenMissing && !snapshot.present) break;
  }
  return logs;
}

/** Asserts every Tab step keeps focus on a visible, non-inert control and (when given) inside the scope. */
export function expectFocusStepsValid(logs: FocusWalkStep[], options: { scope?: string; requireFocusVisible?: boolean; requireFocusRing?: boolean; allowCycleEnd?: boolean } = {}): void {
  const snapshots = logs.map((entry) => entry.snapshot);
  const requireFocusVisible = options.requireFocusVisible ?? true;
  const requireFocusRing = options.requireFocusRing ?? false;
  expect(snapshots.length, "Focus walk recorded at least one step").toBeGreaterThan(0);
  for (const [index, snapshot] of snapshots.entries()) {
    const step = logs[index]!.step;
    if (options.allowCycleEnd && !snapshot.present) continue;
    expect(snapshot.present, `Tab step ${step}: document.activeElement lost to body/document`).toBe(true);
    expect(snapshot.inert, `Tab step ${step}: focus landed inside an inert layer`).toBe(false);
    expect(snapshot.ariaHidden, `Tab step ${step}: focus landed behind aria-hidden`).toBe(false);
    expect(snapshot.visible, `Tab step ${step}: focused control is not visibly rendered (${snapshot.tag} "${snapshot.label}" ${Math.round(snapshot.width)}x${Math.round(snapshot.height)})`).toBe(true);
    if (options.scope) {
      expect(snapshot.inRoot, `Tab step ${step}: focus left ${options.scope} (now on ${snapshot.tag} "${snapshot.label}")`).toBe(true);
    }
    if (requireFocusVisible) {
      expect(snapshot.focusVisible, `Tab step ${step}: keyboard-focused ${snapshot.tag} "${snapshot.label}" lacks :focus-visible`).toBe(true);
    }
    if (requireFocusRing && snapshot.focusRingApplicable) {
      expect(
        snapshot.focusRing,
        `Tab step ${step}: keyboard-focused ${snapshot.tag} "${snapshot.label}" shows no focus ring (outline=${snapshot.outline}, box-shadow=${snapshot.boxShadow})`,
      ).toBe(true);
    }
  }
}

/** Declarative keyboard reachability: Tab (or Shift+Tab) reaches each declared target selector with valid keyboard
 *  focus state, and never lands behind an inert layer or outside the declared scope. */
export async function expectTabReaches(
  page: Page,
  targets: string[],
  options: {
    direction?: "forward" | "backward";
    steps?: number;
    startSelector?: string;
    scope?: string;
    requireFocusVisible?: boolean;
    requireFocusRing?: boolean;
  } = {},
): Promise<FocusWalkStep[]> {
  expect(targets.length, "Tab reachability declares at least one target").toBeGreaterThan(0);
  const steps = options.steps ?? Math.max(12, targets.length * 6);
  const requireFocusVisible = options.requireFocusVisible ?? true;
  const requireFocusRing = options.requireFocusRing ?? false;
  const logs = await walkTabFocus(page, {
    direction: options.direction,
    steps,
    startSelector: options.startSelector,
    scope: options.scope,
    targets,
    requireFocusVisible,
    requireFocusRing,
    stopWhenMissing: true,
  });
  expectFocusStepsValid(logs, {
    scope: options.scope,
    requireFocusVisible,
    requireFocusRing,
    allowCycleEnd: true,
  });
  const reached = new Set(logs.flatMap((entry) => entry.snapshot.matches));
  const missing = targets.filter((selector) => !reached.has(selector));
  expect(missing, `Tab${options.direction === "backward" ? " (Shift+Tab)" : ""} did not reach: ${missing.join(", ")}`).toEqual([]);
  return logs;
}

/** A modal dialog or active popover must keep keyboard focus inside itself on every Tab and Shift+Tab, never falling
 *  behind an inert layer or out to the page. */
export async function expectFocusContained(
  page: Page,
  options: {
    scope: string;
    steps?: number;
    directions?: ("forward" | "backward")[];
    minDistinct?: number;
    requireFocusVisible?: boolean;
    requireFocusRing?: boolean;
  },
): Promise<FocusWalkStep[]> {
  const steps = options.steps ?? 8;
  const directions = options.directions ?? ["forward", "backward"];
  const requireFocusVisible = options.requireFocusVisible ?? true;
  const requireFocusRing = options.requireFocusRing ?? false;
  const inside = await activeFocus(page, { root: options.scope });
  expect(inside.inRoot, `focus should start inside ${options.scope}, found ${inside.tag} "${inside.label}"`).toBe(true);
  const all: FocusWalkStep[] = [];
  for (const direction of directions) {
    const logs = await walkTabFocus(page, { direction, steps, scope: options.scope, requireFocusVisible, requireFocusRing });
    expectFocusStepsValid(logs, {
      scope: options.scope,
      requireFocusVisible,
      requireFocusRing,
    });
    all.push(...logs);
  }
  if ((options.minDistinct ?? 0) > 0) {
    const distinct = new Set(all.filter((entry) => entry.snapshot.present).map((entry) => `${entry.snapshot.tag}:${entry.snapshot.id}:${entry.snapshot.label}`));
    expect(distinct.size, `focus trap visited distinct controls inside ${options.scope}`).toBeGreaterThanOrEqual(options.minDistinct ?? 0);
  }
  return all;
}

export interface FocusCycleOptions {
  scope: string;
  /** Require :focus-visible on every cycle step (default: true). */
  requireFocusVisible?: boolean;
  /** Require a visible outline/ring on non-text controls (default: true). */
  requireFocusRing?: boolean;
  /** Fail when fewer visible focusable controls were found inside the scope (default: 2). */
  minControls?: number;
  /** Opt-in wait (ms) for a focused control revealed by a controlled opacity transition on a `:focus-within` ancestor
   *  (such as message actions that fade in on focus). Default 0: visibility must be immediate. */
  focusRevealMs?: number;
}

export interface FocusCycleReport {
  count: number;
  labels: string[];
  steps: FocusWalkStep[];
}

const FOCUSABLE_SELECTOR = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"]), [contenteditable="true"]';

/**
 * Asserts an overlay opened with focus on the first visible keyboard-focusable control inside its scope, or on the
 * scope element itself when it has no visible control. Focus left outside the scope or on a later control fails closed.
 */
export async function expectModalInitialFocus(
  page: Page,
  options: { scope: string; requireFocusVisible?: boolean },
): Promise<FocusSnapshot> {
  const first = await page.evaluate(({ scope, focusable }) => {
    const root = document.querySelector<HTMLElement>(scope);
    if (!root) return { found: false, matches: false, active: "missing scope", target: "" };
    const visible = [...root.querySelectorAll<HTMLElement>(focusable)].filter((el) => {
      if (el.tabIndex < 0 || el.getClientRects().length === 0 || el.closest("[inert]")) return false;
      for (let node: HTMLElement | null = el; node && node !== root.parentElement; node = node.parentElement) {
        const cs = getComputedStyle(node);
        if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse") return false;
      }
      return true;
    });
    const active = document.activeElement as HTMLElement | null;
    const target = visible[0] ?? root;
    const labelOf = (el: HTMLElement | null) =>
      `${el?.tagName.toLowerCase() ?? "none"} "${(el?.getAttribute("aria-label") || el?.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40)}"`;
    return { found: true, matches: active === target, active: labelOf(active), target: labelOf(target) };
  }, { scope: options.scope, focusable: FOCUSABLE_SELECTOR });
  expect(first.found, `initial focus scope ${options.scope} exists`).toBe(true);
  expect(first.matches, `initial focus is on the first visible control ${first.target} inside ${options.scope} (found ${first.active})`).toBe(true);
  const snapshot = await activeFocus(page, { root: options.scope });
  expectFocusSnapshotValid(snapshot, { scope: options.scope });
  if (options.requireFocusVisible) {
    expect(snapshot.focusVisible, `initial focus on ${snapshot.tag} "${snapshot.label}" lacks :focus-visible`).toBe(true);
  }
  return snapshot;
}

/**
 * Walks real Tab and Shift+Tab keyboard cycles inside a modal or drawer: focuses the first visible control, presses Tab
 * once per control, and asserts focus visits every control in document order and wraps from the last back to the first;
 * then resets to the first control and presses Shift+Tab once per control, asserting the full backward cycle wraps from
 * the first to the last and visits every control in reverse order until focus returns to the first. Every step must stay
 * inside the scope, show :focus-visible and (on non-text controls) a visible outline or ring.
 */
export async function expectTabCycle(page: Page, options: FocusCycleOptions): Promise<FocusCycleReport> {
  const requireFocusVisible = options.requireFocusVisible ?? true;
  const requireFocusRing = options.requireFocusRing ?? true;
  const setup = await page.evaluate(({ scope, focusable }) => {
    const root = document.querySelector<HTMLElement>(scope);
    if (!root) return { count: 0, labels: [] as string[] };
    const visible = () => [...root.querySelectorAll<HTMLElement>(focusable)].filter((el) => {
      if (el.tabIndex < 0 || el.getClientRects().length === 0 || el.closest("[inert]")) return false;
      for (let node: HTMLElement | null = el; node && node !== root.parentElement; node = node.parentElement) {
        const cs = getComputedStyle(node);
        if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse") return false;
      }
      return true;
    });
    const label = (el: HTMLElement) => `${el.tagName.toLowerCase()} "${(el.getAttribute("aria-label") || el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40)}"`;
    const list = visible();
    const state = { list: visible, prev: list[0] ?? null, visited: [] as HTMLElement[], first: list[0] ?? null };
    (window as unknown as { __d5FocusCycle?: typeof state }).__d5FocusCycle = state;
    list[0]?.focus({ preventScroll: true });
    return { count: list.length, labels: list.map(label) };
  }, { scope: options.scope, focusable: FOCUSABLE_SELECTOR });
  expect(setup.count, `Tab cycle found visible controls inside ${options.scope}: ${setup.labels.join(", ")}`).toBeGreaterThanOrEqual(options.minControls ?? 2);
  const checkStep = async (step: number, direction: "forward" | "backward"): Promise<FocusWalkStep & { returnedToFirst: boolean; visited: number }> => {
    let snapshot = await activeFocus(page, { root: options.scope });
    if (snapshot.present && !snapshot.visible && (options.focusRevealMs ?? 0) > 0) {
      // Only a control whose ancestor is a controlled opacity transition may settle after the key event; without that
      // opt-in evidence, or for any other hidden control, the visibility assertion below fails immediately.
      const reveal = await page.evaluate((scope) => {
        const root = document.querySelector<HTMLElement>(scope);
        const active = document.activeElement as HTMLElement | null;
        if (!root || !active || !root.contains(active)) return false;
        for (let node = active.parentElement; node && node !== root.parentElement; node = node.parentElement) {
          const cs = getComputedStyle(node);
          const transitionsOpacity = cs.transitionProperty.split(",").some((part) => part.trim() === "opacity");
          if (transitionsOpacity && Number.parseFloat(cs.opacity) < 1) return true;
        }
        return false;
      }, options.scope);
      if (reveal) {
        await expect
          .poll(async () => {
            const next = await activeFocus(page, { root: options.scope });
            return next.present && next.visible;
          }, {
            message: `cycle step ${step}: focused ${snapshot.tag} "${snapshot.label}" becomes visibly rendered`,
            timeout: options.focusRevealMs,
          })
          .toBe(true);
        snapshot = await activeFocus(page, { root: options.scope });
      }
    }
    expect(snapshot.present, `cycle step ${step}: active element exists`).toBe(true);
    expect(snapshot.inRoot, `cycle step ${step}: focus stays inside ${options.scope} (found ${snapshot.tag} "${snapshot.label}")`).toBe(true);
    expect(snapshot.inert, `cycle step ${step}: focus is not inert`).toBe(false);
    expect(snapshot.ariaHidden, `cycle step ${step}: focus is not behind aria-hidden`).toBe(false);
    expect(snapshot.visible, `cycle step ${step}: focused control is visibly rendered`).toBe(true);
    if (requireFocusVisible) {
      expect(snapshot.focusVisible, `cycle step ${step}: ${snapshot.tag} "${snapshot.label}" lacks :focus-visible`).toBe(true);
    }
    if (requireFocusRing && snapshot.focusRingApplicable) {
      expect(
        snapshot.focusRing,
        `cycle step ${step}: ${snapshot.tag} "${snapshot.label}" shows no focus ring (outline=${snapshot.outline}, box-shadow=${snapshot.boxShadow})`,
      ).toBe(true);
    }
    const order = await page.evaluate((dir) => {
      const state = (window as unknown as {
        __d5FocusCycle?: { list: () => HTMLElement[]; prev: HTMLElement | null; visited: HTMLElement[]; first: HTMLElement | null };
      }).__d5FocusCycle!;
      const list = state.list();
      const active = document.activeElement as HTMLElement | null;
      const activeIndex = active ? list.indexOf(active) : -1;
      const prevIndex = state.prev ? list.indexOf(state.prev) : -1;
      const expectedIndex = prevIndex >= 0
        ? (dir === "forward" ? (prevIndex + 1) % list.length : (prevIndex - 1 + list.length) % list.length)
        : activeIndex;
      const expected = expectedIndex >= 0 ? list[expectedIndex] : null;
      if (active && !state.visited.includes(active)) state.visited.push(active);
      state.prev = active;
      return {
        activeIndex,
        expectedIndex,
        matches: Boolean(active && expected && active === expected),
        returnedToFirst: Boolean(active && state.first && active === state.first),
        visited: state.visited.length,
      };
    }, direction);
    expect(order.matches, `cycle step ${step}: focus order index (expected ${order.expectedIndex}, got ${order.activeIndex} on ${snapshot.tag} "${snapshot.label}")`).toBe(true);
    return { step, snapshot, returnedToFirst: order.returnedToFirst, visited: order.visited };
  };

  const steps: FocusWalkStep[] = [];
  const initialCount = setup.count;
  let returned = false;
  for (let step = 1; step <= Math.max(64, initialCount * 2 + 8); step++) {
    await page.keyboard.press("Tab");
    const entry = await checkStep(step, "forward");
    steps.push({ step: entry.step, snapshot: entry.snapshot });
    if (entry.returnedToFirst) {
      returned = true;
      break;
    }
  }
  expect(returned, `Tab cycle wraps back to the first control inside ${options.scope}`).toBe(true);
  const readCoverage = () => page.evaluate(() => {
    const state = (window as unknown as { __d5FocusCycle?: { list: () => HTMLElement[]; visited: HTMLElement[] } }).__d5FocusCycle!;
    const list = state.list();
    const unvisited = list.filter((el) => !state.visited.includes(el));
    return {
      total: list.length,
      visited: state.visited.length,
      unvisited: unvisited.length,
      unvisitedLabels: unvisited.map((el) => `${el.tagName.toLowerCase()} "${(el.getAttribute("aria-label") || el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40)}"`),
    };
  });
  let coverage = await readCoverage();
  // A lazily enabled control can appear after the first pass; one bounded extra cycle must visit it too.
  for (let extra = 0; coverage.unvisited > 0 && extra < 2; extra++) {
    for (let step = 0; step < Math.max(32, coverage.total + 4); step++) {
      await page.keyboard.press("Tab");
      const entry = await checkStep(steps.length + 1, "forward");
      steps.push({ step: entry.step, snapshot: entry.snapshot });
      if (entry.returnedToFirst) break;
    }
    coverage = await readCoverage();
  }
  expect(coverage.visited, `Tab cycle visited distinct controls inside ${options.scope}`).toBeGreaterThanOrEqual(options.minControls ?? 2);
  expect(coverage.unvisited, `Tab cycle visits every focusable control inside ${options.scope}: unvisited ${coverage.unvisitedLabels.join(", ")}`).toBe(0);
  const forwardVisited = coverage.visited;

  // Full backward cycle: from the first control, Shift+Tab wraps to the last and continues through every focusable
  // control in reverse order until focus returns to the first control.
  await page.evaluate(() => {
    const state = (window as unknown as {
      __d5FocusCycle?: { first: HTMLElement | null; prev: HTMLElement | null; visited: HTMLElement[] };
    }).__d5FocusCycle!;
    state.first?.focus({ preventScroll: true });
    state.prev = state.first;
    state.visited = [];
  });
  let backwardReturned = false;
  for (let step = 1; step <= Math.max(64, initialCount * 2 + 8); step++) {
    await page.keyboard.press("Shift+Tab");
    const entry = await checkStep(steps.length + 1, "backward");
    steps.push({ step: entry.step, snapshot: entry.snapshot });
    if (entry.returnedToFirst) {
      backwardReturned = true;
      break;
    }
  }
  expect(backwardReturned, `Shift+Tab cycle wraps back to the first control inside ${options.scope}`).toBe(true);
  let backwardCoverage = await readCoverage();
  for (let extra = 0; backwardCoverage.unvisited > 0 && extra < 2; extra++) {
    for (let step = 0; step < Math.max(32, backwardCoverage.total + 4); step++) {
      await page.keyboard.press("Shift+Tab");
      const entry = await checkStep(steps.length + 1, "backward");
      steps.push({ step: entry.step, snapshot: entry.snapshot });
      if (entry.returnedToFirst) break;
    }
    backwardCoverage = await readCoverage();
  }
  expect(backwardCoverage.visited, `Shift+Tab cycle visited distinct controls inside ${options.scope}`).toBeGreaterThanOrEqual(options.minControls ?? 2);
  expect(
    backwardCoverage.unvisited,
    `Shift+Tab cycle visits every focusable control inside ${options.scope}: unvisited ${backwardCoverage.unvisitedLabels.join(", ")}`,
  ).toBe(0);
  await page.evaluate(() => { delete (window as unknown as { __d5FocusCycle?: unknown }).__d5FocusCycle; });
  return { count: forwardVisited, labels: setup.labels, steps };
}

/** Lists the validity problems of a focus snapshot (pure; also used by synthetic anti-vacuity self-checks). */
export function focusSnapshotFailures(snapshot: FocusSnapshot, options: { scope?: string } = {}): string[] {
  const failures: string[] = [];
  if (!snapshot.present) failures.push("document.activeElement is a real control (not body)");
  if (snapshot.inert) failures.push("activeElement is not behind an inert layer");
  if (snapshot.ariaHidden) failures.push("activeElement is not behind aria-hidden");
  if (!snapshot.visible) failures.push("activeElement is visibly rendered");
  if (options.scope && !snapshot.inRoot) failures.push(`activeElement stays inside ${options.scope}`);
  return failures;
}

/** Asserts a focus snapshot has a valid, visible, non-inert active element (optionally inside a scope). */
export function expectFocusSnapshotValid(snapshot: FocusSnapshot, options: { scope?: string } = {}): void {
  expect(focusSnapshotFailures(snapshot, options)).toEqual([]);
}

/** The current focus is not behind an inert or aria-hidden layer and is visibly rendered. */
export async function expectActiveFocusValid(page: Page, options: { scope?: string } = {}): Promise<FocusSnapshot> {
  const snapshot = await activeFocus(page, { root: options.scope });
  expectFocusSnapshotValid(snapshot, options);
  return snapshot;
}

/** Presses Escape, expects the overlay to close, and checks focus returns cleanly to the declared trigger (or, without
 *  a trigger, to a visible non-inert control). */
export async function expectEscapeRestoresFocus(
  page: Page,
  options: {
    overlay: Locator;
    trigger?: Locator;
    triggerSelector?: string;
    key?: string;
    scope?: string;
  },
): Promise<FocusSnapshot> {
  await expect(options.overlay, "overlay is open before Escape").toBeVisible();
  await page.keyboard.press(options.key ?? "Escape");
  await expect(options.overlay, "overlay closes on Escape").toBeHidden();
  if (options.trigger) {
    await expect
      .poll(async () => options.trigger!.evaluate((el) => document.activeElement === el || el.contains(document.activeElement)).catch(() => false), {
        message: "focus returns to the overlay trigger after Escape",
        timeout: 3_000,
      })
      .toBe(true);
  } else if (options.triggerSelector) {
    const triggerSelector = options.triggerSelector;
    await expect
      .poll(async () => page.evaluate((selector) => Boolean(document.activeElement?.matches(selector)), triggerSelector), {
        message: `focus returns to ${triggerSelector} after Escape`,
        timeout: 3_000,
      })
      .toBe(true);
  }
  return expectActiveFocusValid(page, { scope: options.scope });
}
