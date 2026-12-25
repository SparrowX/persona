// The shared review page's texts (main.ts). The page ships without the app's i18n module, so this is the part of its
// `t()` the page needs: `{name}` placeholders and plural forms.

/**
 * The text named `name` in `texts`, with `vars` filled in. A numeric `count` picks `<name>_one` / `<name>_other` by the
 * language's plural rules when those exist, as the app's own `t()` does (src/i18n/index.ts): "1 comment", "2 comments".
 * An unknown name comes back as itself.
 */
export function reviewText(texts: Record<string, string | undefined>, rules: Intl.PluralRules, name: string, vars?: Record<string, string | number>): string {
  const counted = typeof vars?.count === "number" ? (texts[`${name}_${rules.select(vars.count)}`] ?? texts[`${name}_other`]) : undefined;
  let out = counted ?? texts[name] ?? name;
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      out = out.replace(`{${k}}`, String(v));
    }
  }
  return out;
}
