package i18n

import "sync"

// CatalogMatcher tells which of a set of catalog strings a text is worded as, in any language, its placeholders filled
// with anything (a {count} with digits). It reads the text exactly, as DeploymentText does: a text that only quotes part
// of a string, or adds to it, is none of them. For a reader that must know the hub's own words back off a transcript,
// where nothing else marks them (#24235). Safe for concurrent use.
type CatalogMatcher struct{ index func() *templateIndex }

// NewCatalogMatcher matches the catalog keys eligible takes; their templates are built the first time it is used.
func NewCatalogMatcher(eligible func(key string) bool) *CatalogMatcher {
	return &CatalogMatcher{index: sync.OnceValue(func() *templateIndex { return indexTemplates(makeCatalogTemplates(eligible)) })}
}

// Key is the key text is worded as, its plural forms under their base key; "" for none.
func (m *CatalogMatcher) Key(text string) string {
	x := m.index()
	for _, i := range x.candidates(text) {
		if t := &x.forms[i]; t.match(text) != nil {
			return t.key
		}
	}
	return ""
}

// Text is text in l when it is worded as one of the strings in the default language, as a node writes them for the hub to
// word again, its placeholders' values kept as they are; any other text as it is. The other languages' wordings do not
// count: a sentence some program wrote in English may happen to fit one.
func (m *CatalogMatcher) Text(l Lang, text string) string {
	x := m.index()
	for _, i := range x.candidates(text) {
		t := &x.forms[i]
		if t.lang != Default {
			continue
		}
		match := t.match(text)
		if match == nil {
			continue
		}
		args := Args{}
		for n, name := range t.names {
			args[name] = Verbatim(match[n+1])
		}
		return T(l, t.key, args)
	}
	return text
}
