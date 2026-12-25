// The first screen's part of the page's stylesheet (docs/web/web.md "The first screen's stylesheet"). src/styles.css
// builds into one file with the rules of every page; vite.config.ts's startup-preload links this part of it instead, and
// the whole file takes its place once the first screen is drawn (src/lib/rest-styles.ts). A rule is left out only when it
// needs a class that no code running before then names, so what is drawn before then looks the same with either file.
// Build time only.
import postcss, { type AtRule } from "postcss";

/** The frames of what opens beside or over the conversation (under src/). They draw with the part too, when the whole
 *  file cannot be had: without their rules the side panel takes the conversation's place. */
export const FRAMES = ["views/shell/overlays/SidePanel.tsx", "views/shell/overlays/Palette.tsx"];

const NESTED = /^:(?:not|is|where|has|matches|-webkit-any|-moz-any)\(/;
const CLASS = /\.((?:\\[0-9a-fA-F]{1,6}\s?|\\.|[\w-]|[^\0-\x7F])+)/g;
const unescape = (name: string) => name.replace(/\\(?:([0-9a-fA-F]{1,6})\s?|(.))/g, (_, hex: string | undefined, char: string) => (hex ? String.fromCodePoint(parseInt(hex, 16)) : char));

/** The classes an element, or one above it, must carry for `selector` to match. Those inside :not(), :is(), :where() and
 *  :has() are not counted: a rule may match without them, so they never leave it out. A dot in an attribute's value is no
 *  class. */
export function neededClasses(selector: string): string[] {
  let flat = "";
  let depth = 0;
  let attribute = ""; // inside [ ]: "]", or the quote that closes its value
  for (let i = 0; i < selector.length; i++) {
    const c = selector[i];
    if (c === "\\") {
      if (!depth && !attribute) flat += selector.slice(i, i + 2);
      i++;
    } else if (attribute) {
      if (c === attribute) attribute = c === "]" ? "" : "]";
      else if (attribute === "]" && (c === '"' || c === "'")) attribute = c;
    } else if (c === "[") attribute = "]";
    else if (depth) depth += c === "(" ? 1 : c === ")" ? -1 : 0;
    else {
      const nested = c === ":" ? NESTED.exec(selector.slice(i, i + 14)) : null;
      if (nested) {
        depth = 1;
        i += nested[0].length - 1;
      } else flat += c;
    }
  }
  return [...flat.matchAll(CLASS)].map((m) => unescape(m[1]));
}

/** `css` without the rules that need a class `code` never names (`code`: everything that runs before the whole file is in). */
export function firstScreenCss(css: string, code: string): string {
  const known = new Map<string, boolean>();
  const named = (name: string) => {
    let hit = known.get(name);
    // A script writes a backslash in a class name its own way (content-['\\201c']), so such a name is taken as named.
    if (hit === undefined) known.set(name, (hit = name.includes("\\") || code.includes(name)));
    return hit;
  };
  const root = postcss.parse(css);
  root.walkRules((rule) => {
    if (rule.parent?.type === "atrule" && /keyframes$/.test((rule.parent as AtRule).name)) return;
    if (!rule.selectors.some((s) => neededClasses(s).every(named))) rule.remove();
  });
  // An @layer keeps its place in the order even when nothing is left in it.
  for (let more = true; more;) {
    more = false;
    root.walkAtRules((rule) => {
      if (rule.nodes && !rule.nodes.length && rule.name !== "layer") {
        rule.remove();
        more = true;
      }
    });
  }
  return root.toString();
}
