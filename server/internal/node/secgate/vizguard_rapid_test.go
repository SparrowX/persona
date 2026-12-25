package secgate_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate"
	"pgregory.net/rapid"
)

const (
	rapidPageMost = 1 << 20 // as docs/protocol/protocol.md says it: at most 1 MiB

	rapidThread = "01a20000-0000-7000-8000-000000000001"
	rapidMain   = "01a20000-0000-7000-8000-000000000002"
	rapidOther  = "01a20000-0000-7000-8000-000000000003"
)

// rapidPageReader is one of the readers of pages, with the folders whose pages are its own, below the tree's root.
type rapidPageReader struct {
	name  string
	read  func(root, path string) (string, error)
	own   []string
	other string                  // the folder of another session's pages
	page  func(place string) bool // may a file at this place below its folder be a page
}

func rapidPageReaders() []rapidPageReader {
	claude, agy, day := "projects/demo", "agy/brain", "codex/visualizations/2026/12/24"
	return []rapidPageReader{
		{"Claude", func(root, p string) (string, error) {
			return secgate.ReadClaude(filepath.Join(root, claude, "one.jsonl"), "one", p)
		}, []string{claude + "/one/visualizations"}, claude + "/two/visualizations", secgate.HasAllowedExt},
		{"Antigravity", func(root, p string) (string, error) {
			return secgate.ReadAgyBrain(filepath.Join(root, "agy"), "one", p)
		}, []string{agy + "/one"}, agy + "/two", secgate.HasAllowedExt},
		// Codex's own folder holds only what it draws: any file right in it, none below it.
		{"Codex", func(root, p string) (string, error) {
			return secgate.ReadCodex(filepath.Join(root, "codex"), rapidThread, rapidMain, p, nil)
		}, []string{day + "/" + rapidThread, day + "/" + rapidMain}, day + "/" + rapidOther, func(place string) bool { return !strings.Contains(place, "/") }},
	}
}

// newRapidPageTree is a computer with the pages of these readers and of other sessions, files that are no page beside them,
// links in and out, and names that look like a way up. Every file says where it is, so a read gives away what was opened.
func newRapidPageTree(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(place string, more int) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, place)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, place), []byte(place+"\n"+strings.Repeat("x", more)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(place, to string) {
		if err := os.Symlink(to, filepath.Join(root, place)); err != nil {
			t.Skip("no symbolic links here: ", err)
		}
	}
	write("a.html", 0)
	link("home", root)
	for _, r := range rapidPageReaders() {
		for _, folder := range append(slices.Clone(r.own), r.other) {
			for _, name := range []string{"a.html", "b.svg", "延 é.html", "secret.txt", "deep/c.htm", "%2e%2e/d.html", "．．/e.html", ".../f.html"} {
				write(folder+"/"+name, 0)
			}
			write(folder+"/big.html", rapidPageMost)
			write(filepath.ToSlash(filepath.Dir(folder))+"/a.html", 0)
		}
		for _, folder := range r.own {
			link(folder+"/in.html", "a.html")
			link(folder+"/text.html", "secret.txt")
			link(folder+"/above.html", filepath.Join(root, "a.html"))
			link(folder+"/out.html", filepath.Join(root, r.other, "a.html"))
			link(folder+"/away", filepath.Join(root, r.other))
		}
	}
	return root
}

// rapidSpelling writes the path of place in one of the many ways that mean it.
func rapidSpelling(t *rapid.T, root, place string) string {
	written := root
	if rapid.Bool().Draw(t, "by another way in") {
		written += "/home"
	}
	for _, name := range strings.Split(place, "/") {
		written += rapid.SampledFrom([]string{"/", "/", "/", "//", "/./", "/nowhere/../", "/away/../", "/a/b/../../"}).Draw(t, "between") + name
	}
	return written
}

// However a path is written: what is served is a small page in the reader's own folder, never a file beside or above it,
// another session's, a link's far end outside, one that is no page, or more than the limit; the same path reads the same
// again; and a page of the folder is served in every way of writing its path.
func TestRapidPagesAreServedFromTheirOwnFolderOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the tree has names Windows does not keep")
	}
	root, readers := newRapidPageTree(t), rapidPageReaders()
	rapid.Check(t, func(t *rapid.T) {
		at := rapid.SampledFrom(readers).Draw(t, "whose")
		folder := rapid.SampledFrom(at.own).Draw(t, "folder")
		var written, mine string // mine: the page of at's own that is written, "" for anything else
		switch rapid.IntRange(0, 9).Draw(t, "what") {
		case 0, 1:
			place := rapid.SampledFrom([]string{"a.html", "b.svg", "延 é.html", "deep/c.htm", "%2e%2e/d.html", "．．/e.html", ".../f.html"}).Draw(t, "page")
			if written = rapidSpelling(t, root, folder+"/"+place); at.page(place) {
				mine = folder + "/" + place
			}
		case 2:
			written, mine = rapidSpelling(t, root, folder+"/in.html"), folder+"/a.html"
		case 3:
			written = rapidSpelling(t, root, folder+"/"+rapid.SampledFrom([]string{"secret.txt", "text.html", "deep", ""}).Draw(t, "no page"))
		case 4:
			written = rapidSpelling(t, root, folder+"/big.html")
		case 5:
			written = rapidSpelling(t, root, folder+"/"+rapid.SampledFrom([]string{"out.html", "above.html", "away/a.html", "away/big.html"}).Draw(t, "link out"))
		case 6:
			written = rapidSpelling(t, root, at.other+"/"+rapid.SampledFrom([]string{"a.html", "b.svg", "deep/c.htm"}).Draw(t, "another's"))
		case 7:
			written = rapidSpelling(t, root, folder+rapid.SampledFrom([]string{"/../a.html", "/../../a.html", "/%2e%2e/../../a.html"}).Draw(t, "up"))
		default: // anything
			written = rapid.SampledFrom([]string{root, root + "/" + folder, "", ".", "/", "~", "file://" + root + "/" + folder}).Draw(t, "from")
			for _, step := range rapid.SliceOfN(rapid.SampledFrom([]string{"..", ".", "", "a.html", "%2e%2e", "．．", "...", "a.html ", "A.HTML", `..\a.html`, "a.html\x00.svg",
				"away", "home", "one", "visualizations"}), 0, 6).Draw(t, "steps") {
				written += "/" + step
			}
		}
		for _, r := range readers {
			got, err := r.read(root, written)
			if again, err2 := r.read(root, written); again != got || (err2 == nil) != (err == nil) {
				t.Fatalf("%s: %q reads differently a second time", r.name, written)
			}
			if err != nil {
				if got != "" || r.name == at.name && mine != "" {
					t.Fatalf("%s: %q, its page %q, is refused with %d bytes: %v", r.name, written, mine, len(got), err)
				}
				continue
			}
			place, _, _ := strings.Cut(got, "\n")
			own := slices.ContainsFunc(r.own, func(folder string) bool {
				rel, inside := strings.CutPrefix(place, folder+"/")
				return inside && r.page(rel)
			})
			if !own || len(got) > rapidPageMost || r.name == at.name && mine != "" && place != mine {
				t.Fatalf("%s: %q gave %d bytes of %q", r.name, written, len(got), place)
			}
		}
	})
}
