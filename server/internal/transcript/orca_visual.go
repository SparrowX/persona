package transcript

import (
	"strings"
	"unicode/utf16"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// An agent in an Orca chat shows an HTML page in its reply: it writes the page into the chat's own folder and names it
// on a line by itself, outside code blocks (docs/integrations/orca.md "Inline visuals"):
//
//	::orca-visual{file="latency-by-region.html" title="Latency by region"}
//
// The line becomes a visualization item whose path is that bare file name. Only Orca knows the folder, so the node asks
// it for the page (orcahost.ReadVisual) and never opens a path from here. A line Orca would not take stays as written.
// So does one on a Claude line not written in an Orca chat (orcaEntrypoint): only the agents of Orca's chats are told
// about it, so elsewhere it is somebody's words about it. Codex names its client once per thread, not per line, so a
// Codex reply is read the same whoever ran it.
const (
	orcaVisualPrefix = "::orca-visual{"
	// orcaVisualsMost is how many of a reply's pages Orca shows; the lines after them stay as written.
	orcaVisualsMost = 8
	// The longest line, file name and title Orca takes, in UTF-16 units.
	orcaVisualLineMost  = 512
	orcaVisualFileMost  = 128
	orcaVisualTitleMost = 120
)

var (
	orcaVisualFileRe = lazyre.New(`^[\p{L}\p{N}][\p{L}\p{M}\p{N}._-]*\.html$`)
	orcaVisualAttrRe = lazyre.New(`^([a-z]+)="([^"\\\x00-\x1f\x7f]*)"(?:[ \t]+|$)`)
	// windowsDeviceRe: names Windows gives to devices, which Orca refuses as a page's on every system.
	windowsDeviceRe = lazyre.New(`(?i)^(?:con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])$`)
)

// OrcaVisualFile is a visualization's path when it is the name of a page in an Orca chat's folder. Every other
// visualization has an absolute path.
func OrcaVisualFile(path string) (file string, ok bool) {
	device, _, _ := strings.Cut(path, ".")
	if utf16Len(path) > orcaVisualFileMost || !orcaVisualFileRe.MatchString(path) || strings.Contains(path, "..") ||
		windowsDeviceRe.MatchString(device) {
		return "", false
	}
	return path, true
}

// OrcaVisuals is a reply read from Orca's own journal: its words, and the pages of the chat's folder its lines name. The
// pages other tools show (codex_visualize.go) are files of this computer, which a transcript's reader looks for: here
// their lines stay as written.
func OrcaVisuals(reply string) (words string, pages []VisualizationRef) {
	if !strings.Contains(reply, orcaVisualPrefix) {
		return reply, nil
	}
	return splitVisualDirectives(reply, false, true)
}

// OrcaVisualsNamed is such a reply where only words are shown: what its pages are called stands after its words.
func OrcaVisualsNamed(reply string) string {
	words, pages := OrcaVisuals(reply)
	if len(pages) == 0 {
		return reply
	}
	return strings.TrimSpace(words + "\n\n" + visualizationNames(pages))
}

// orcaVisualOf is the page a line of a reply names, by Orca's rules: at most three spaces before it (more is a code
// block), quoted attributes without escapes, none twice; one not known here is passed over.
func orcaVisualOf(line string) (VisualizationRef, bool) {
	rest, ok := strings.CutPrefix(strings.TrimLeft(line, " "), orcaVisualPrefix)
	if !ok || utf16Len(line) > orcaVisualLineMost || len(line)-len(rest)-len(orcaVisualPrefix) > 3 {
		return VisualizationRef{}, false
	}
	if rest, ok = strings.CutSuffix(strings.TrimRight(rest, " \t"), "}"); !ok {
		return VisualizationRef{}, false
	}
	attrs := map[string]string{}
	for rest = strings.TrimLeft(rest, " \t"); rest != ""; {
		m := orcaVisualAttrRe.FindStringSubmatch(rest)
		if m == nil {
			return VisualizationRef{}, false
		}
		if _, twice := attrs[m[1]]; twice {
			return VisualizationRef{}, false
		}
		attrs[m[1]], rest = m[2], rest[len(m[0]):]
	}
	file, ok := OrcaVisualFile(attrs["file"])
	title := strings.TrimSpace(attrs["title"])
	if !ok || utf16Len(title) > orcaVisualTitleMost {
		return VisualizationRef{}, false
	}
	return VisualizationRef{Path: file, Title: title}, true
}

// utf16Len is s's length as JavaScript counts it, which Orca's limits are in.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
