package light

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The bridge is written out once per version, and older versions go.
func TestPaseoBridgeIsWrittenOut(t *testing.T) {
	const paseoPackage = "persona-paseo-runtime"
	dir := filepath.Join(t.TempDir(), paseoPackage)
	files := []runtimepkg.File{{Path: "paseo/bridge.mjs", Data: []byte("// v1")}, {Path: "runtime-sdk/index.js", Data: []byte("export {}")}}
	pkg := &runtimepkg.Package{Name: paseoPackage, Files: files, Hash: runtimepkg.Hash(files)}
	got, err := WritePackage(dir, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(got, "paseo", "bridge.mjs")); string(b) != "// v1" || filepath.Base(got) != pkg.Hash {
		t.Fatalf("wrote %s: %q", got, b)
	}
	again, err := WritePackage(dir, pkg)
	if err != nil || again != got {
		t.Fatalf("again %s %v", again, err)
	}
	files2 := []runtimepkg.File{{Path: "paseo/bridge.mjs", Data: []byte("// v2")}}
	pkg2 := &runtimepkg.Package{Name: paseoPackage, Files: files2, Hash: runtimepkg.Hash(files2)}
	if _, err := WritePackage(dir, pkg2); err != nil {
		t.Fatal(err)
	}
	if DirExists(got) {
		t.Fatal("the older version stayed")
	}
	bad := &runtimepkg.Package{Name: paseoPackage, Files: []runtimepkg.File{{Path: "../escape.js"}}, Hash: "x"}
	if _, err := WritePackage(dir, bad); err == nil {
		t.Fatal("a path out of the package was written")
	}
}

func TestWritePackageWithReservationReplacesOwnLease(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "persona-test-runtime")
	f1 := []runtimepkg.File{{Path: "index.mjs", Data: []byte("v1")}}
	p1 := &runtimepkg.Package{Name: "test", Files: f1, Hash: runtimepkg.Hash(f1)}
	got1, err := WritePackageWithReservation(dir, p1, true)
	if err != nil {
		t.Fatal(err)
	}
	if !packageVersionActive(dir, p1.Hash) {
		t.Fatal("reserved generation should be marked active")
	}
	f2 := []runtimepkg.File{{Path: "index.mjs", Data: []byte("v2")}}
	p2 := &runtimepkg.Package{Name: "test", Files: f2, Hash: runtimepkg.Hash(f2)}
	if _, err := WritePackageWithReservation(dir, p2, true); err != nil {
		t.Fatal(err)
	}
	if DirExists(got1) {
		t.Fatal("previous self-reserved generation was not pruned on upgrade")
	}
	if !packageVersionActive(dir, p2.Hash) {
		t.Fatal("new reserved generation should be marked active")
	}
}
