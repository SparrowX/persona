package i18n

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// A text a node worded from the catalog, put in the default language again, is the same text: whatever names and words
// stand in it, none is lost, moved or read as part of the string. In every other language they are all still there.
func TestRapidCatalogMatcherKeepsTheValues(t *testing.T) {
	m := NewCatalogMatcher(func(key string) bool { return strings.HasPrefix(key, "node-orca.") })
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(readCatalog(Default))), func(key string) bool { return !strings.HasPrefix(key, "node-orca.") })
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.SampledFrom(keys).Draw(t, "key")
		value := rapid.OneOf(rapid.StringMatching(`[A-Za-z0-9 .,:“”{}#%-]{1,20}`), rapid.SampledFrom([]string{"「引用」", "已完成", "：", "{name}", "修复\nthe parser"}))
		args, values := Args{}, []string{}
		for _, loc := range deploymentPlaceholders.FindAllStringSubmatch(readCatalog(Default)[key], -1) {
			v := value.Draw(t, loc[1])
			args[loc[1]], values = Verbatim(v), append(values, v)
		}
		text := T(Default, key, args)
		if got := m.Text(Default, text); got != text {
			t.Fatalf("%s: %q became %q", key, text, got)
		}
		if slices.ContainsFunc(values, func(v string) bool { return strings.ContainsAny(v, "「」：完") }) {
			return // read apart in more than one way
		}
		for _, l := range Langs {
			got := m.Text(l, text)
			for _, v := range values {
				if !strings.Contains(got, v) {
					t.Fatalf("%s in %s lost %q: %q", key, l, v, got)
				}
			}
			if want := T(l, key, args); got != want {
				t.Fatalf("%s in %s: %q, want %q", key, l, got, want)
			}
		}
	})
}
