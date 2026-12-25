package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// GlobLiteralLast is filepath.Glob(pattern) for a pattern whose last element names one file
// (<id>.jsonl under projects/*): it globs the directories and looks for that name in each with an
// Lstat, as Glob matches it, instead of reading every directory's names the way Glob does. A row
// whose transcript is in no projects directory (another runtime's session, a pane before its first
// line) looked for it twice a pass, reading all 419 project directories each time (#19447). A
// pattern with a metacharacter in its last element goes to Glob as it is.
//
// This is the pure filesystem core of the node root's globLiteralLast wrapper; the meta-character
// rule mirrors usagemeterlocal.HasGlobMeta (filepath.Glob's own hasMeta).
func GlobLiteralLast(pattern string) []string {
	dir, file := filepath.Split(pattern)
	if file == "" || hasGlobMetaC1(file) || !hasGlobMetaC1(dir) {
		m, _ := filepath.Glob(pattern)
		return m
	}
	dirs, _ := filepath.Glob(filepath.Clean(dir))
	var out []string
	for _, d := range dirs {
		p := filepath.Join(d, file)
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// hasGlobMetaC1 reports whether path holds a character filepath.Glob treats as a pattern. It keeps
// the same GOOS-dependent table as usagemeterlocal.HasGlobMeta so the core needs no node-side
// dependency edge.
func hasGlobMetaC1(path string) bool {
	meta := `*?[\`
	if runtime.GOOS == "windows" {
		meta = `*?[`
	}
	return strings.ContainsAny(path, meta)
}
