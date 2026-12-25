// The first character of a name, for a letter avatar: a whole flag, joined emoji or accented letter, never half of one.
const graphemes = typeof Intl !== "undefined" && "Segmenter" in Intl ? new Intl.Segmenter() : undefined;

/** `s` as whole characters. A browser without `Intl.Segmenter` gets code points. */
export function characters(s: string): string[] {
  return graphemes ? Array.from(graphemes.segment(s), (g) => g.segment) : Array.from(s);
}

/** `name`'s first character as written, "" for a blank name. A browser without `Intl.Segmenter` gets the first code point. */
export function firstCharacter(name: string): string {
  const s = name.trim();
  return graphemes?.segment(s).containing(0)?.segment ?? Array.from(s)[0] ?? "";
}
