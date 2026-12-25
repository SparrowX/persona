package orca

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Images for Orca go to the user's cache, not the shared temp folder, and the ones Orca has long read are removed.
func TestOrcaImagesInTheUserCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the user cache folder is LocalAppData on Windows")
	}
	home, tmp := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cache, "persona", "orca-images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old, fresh := filepath.Join(dir, "old.png"), filepath.Join(dir, "fresh.png")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-ImageKeep - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	paths, err := Images([]proto.Image{{Mime: "image/png", Data: "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png bytes"))}})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || filepath.Dir(paths[0]) != dir || strings.HasPrefix(paths[0], tmp) {
		t.Fatalf("paths %v, want in %s", paths, dir)
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "png bytes" {
		t.Fatalf("read %q (%v)", b, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("an image older than a day is still there (%v)", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("a recent image was removed: %v", err)
	}
}

// A waiting message's pictures come back from their files as they are; what is gone, no picture, no file or too large is
// left out.
func TestPicturesReadsBackWhatIsThere(t *testing.T) {
	const png, heic = "\x89PNG\r\n\x1a\n.....", "ftypheic"
	dir := t.TempDir()
	for name, content := range map[string]string{"shot.png": png, "no-ending": png, "photo.HEIC": heic, "notes.png": "words", "large.png": png} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(dir, "large.png"), pictureMax+1); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, name := range []string{"shot.png", "gone.png", "notes.png", ".", "large.png", "no-ending", "photo.HEIC"} {
		paths = append(paths, filepath.Join(dir, name))
	}
	got := Pictures(paths)
	want := []proto.Image{{Mime: "image/png", Data: png}, {Mime: "image/png", Data: png}, {Mime: "image/heic", Data: heic}}
	if len(got) != len(want) {
		t.Fatalf("read back %d pictures, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Mime != w.Mime || got[i].Data != base64.StdEncoding.EncodeToString([]byte(w.Data)) {
			t.Errorf("picture %d is %s, %d characters", i, got[i].Mime, len(got[i].Data))
		}
	}
}
