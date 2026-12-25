package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestValidExtGuideFileName(t *testing.T) {
	cases := map[string]bool{
		"guide.md":   true,
		"a-b_1.md":   true,
		".hidden.md": false, // leading dot
		"noext":      false,
		"../x.md":    false,
		"a/b.md":     false,
		"a\\b.md":    false,
		"x.MD":       false, // suffix must be lowercase .md
	}
	for name, want := range cases {
		if got := validExtGuideFileName(name); got != want {
			t.Errorf("validExtGuideFileName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestValidateExtensionGuidesSortsAndRejectsDuplicates(t *testing.T) {
	guides := []nodeproto.ExtensionGuideFile{
		{FileName: "b.md", Content: "B"},
		{FileName: "a.md", Content: "A"},
	}
	wanted, names, err := validateExtensionGuides(guides)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := strings.Join(names, ","); got != "a.md,b.md" {
		t.Fatalf("names = %v, want sorted", names)
	}
	if wanted["a.md"] != "A" || wanted["b.md"] != "B" {
		t.Fatalf("wanted map wrong: %v", wanted)
	}
	if _, _, err := validateExtensionGuides([]nodeproto.ExtensionGuideFile{
		{FileName: "a.md"}, {FileName: "a.md"},
	}); err == nil {
		t.Fatal("expected duplicate name error")
	}
	if _, _, err := validateExtensionGuides([]nodeproto.ExtensionGuideFile{{FileName: "../bad.md"}}); err == nil {
		t.Fatal("expected invalid name error")
	}
}

func TestMergeSortedNames(t *testing.T) {
	got := mergeSortedNames([]string{"b", "a"}, map[string]bool{"a": true, "c": true})
	if want := []string{"a", "b", "c"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("mergeSortedNames = %v, want %v", got, want)
	}
}

func TestExtGuidesMarkerRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marker")
	if err := os.WriteFile(path, formatExtGuidesMarker([]string{"a.md", "b.md"}), 0o600); err != nil {
		t.Fatal(err)
	}
	managed, ok, err := readExtGuidesMarker(path)
	if err != nil || !ok {
		t.Fatalf("read marker: ok=%v err=%v", ok, err)
	}
	if !managed["a.md"] || !managed["b.md"] || len(managed) != 2 {
		t.Fatalf("managed = %v", managed)
	}

	foreign := filepath.Join(dir, "foreign")
	if err := os.WriteFile(foreign, []byte("# something else\nx.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := readExtGuidesMarker(foreign); ok {
		t.Fatal("foreign marker must not be recognized")
	}
}
