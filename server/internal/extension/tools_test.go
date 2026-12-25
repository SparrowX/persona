package extension

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// tgz is a .tar.gz of files (name → content; a name ending in * is executable, without the star).
func tgz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		mode := int64(0o644)
		if n, ok := strings.CutSuffix(name, "*"); ok {
			name, mode = n, 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// fakeDownloads serves Fetch from files by URL and counts the requests.
type fakeDownloads struct {
	mu    sync.Mutex
	files map[string][]byte
	got   []string
}

func (f *fakeDownloads) install(t *testing.T) {
	old := Fetch
	t.Cleanup(func() { Fetch = old })
	Fetch = func(_ context.Context, u string, w io.Writer) error {
		f.mu.Lock()
		f.got = append(f.got, u)
		b, ok := f.files[u]
		f.mu.Unlock()
		if !ok {
			return errors.New("HTTP 404")
		}
		_, err := w.Write(b)
		return err
	}
}

func (f *fakeDownloads) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.got)
}

const (
	nodeURL = "https://dl.example.com/fakenode-1.0.0.tar.gz"
	npmReg  = "https://npm.example.com"
)

// toolFixtures: an archive tool "fakenode" (prints v1.0.0) and an npm tool "hello-cli" that runs fakenode, so it
// only works with fakenode on PATH.
func toolFixtures(t *testing.T) (*fakeDownloads, map[string]any, map[string]any) {
	node := tgz(t, map[string]string{"fakenode-1.0.0/bin/fakenode*": "#!/bin/sh\necho v1.0.0\n"})
	npm := tgz(t, map[string]string{
		"package/package.json":  `{"name": "@example/hello-cli", "version": "2.3.4", "bin": {"hello-cli": "dist/index.js"}}`,
		"package/dist/index.js": "#!/bin/sh\nfakenode >/dev/null || exit 3\necho hello-cli 2.3.4\n", // not executable in the tarball
	})
	nsum := sha256.Sum256(node)
	isum := sha512.Sum512(npm)
	f := &fakeDownloads{files: map[string][]byte{
		nodeURL: node,
		npmReg + "/@example/hello-cli/-/hello-cli-2.3.4.tgz": npm,
	}}
	nodeSpec := map[string]any{"name": "fakenode", "version": "1.0.0",
		"check":   map[string]any{"min_version": "1.0.0"},
		"archive": map[string]any{platform: map[string]any{"url": nodeURL, "sha256": hex.EncodeToString(nsum[:]), "path": "fakenode-1.0.0/bin/fakenode"}}}
	npmSpec := map[string]any{"name": "hello-cli", "version": "2.3.4", "requires": []any{"fakenode"},
		"check": map[string]any{"args": []any{"--version"}},
		"npm": map[string]any{"package": "@example/hello-cli", "version": "2.3.4", "registry": npmReg,
			"integrity": "sha512-" + base64.StdEncoding.EncodeToString(isum[:])}}
	return f, nodeSpec, npmSpec
}

// noToolSandbox: extensions on this hub do not run in a Linux sandbox, whatever the machine running the test has.
func noToolSandbox(t *testing.T) {
	old := toolSandbox
	t.Cleanup(func() { toolSandbox = old })
	toolSandbox = func() string { return "" }
}

func noMachineTools(t *testing.T) {
	old := LookTool
	t.Cleanup(func() { LookTool = old })
	LookTool = func(string, string) string { return "" }
}

func installWithTools(t *testing.T, r *Registry, change func(m map[string]any)) (*Extension, []string) {
	t.Helper()
	ctx := context.Background()
	pkg := t.TempDir()
	writePackage(t, pkg, change)
	pv, err := r.Preview(ctx, "dir:"+pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var steps []string
	ctx = WithProgress(ctx, func(step string, ev StepEvent) {
		if step == StepTools {
			mu.Lock()
			steps = append(steps, fmt.Sprintf("%s:%s:%s", ev.State, ev.Tool, ev.ToolState))
			mu.Unlock()
		}
	})
	p, err := r.Install(ctx, pv.ID, pv.Digest, "cli")
	if err != nil {
		t.Fatal(err)
	}
	return p, steps
}

func TestToolsInstallOnPATH(t *testing.T) {
	noMachineTools(t)
	f, nodeSpec, npmSpec := toolFixtures(t)
	f.install(t)
	r, _, _ := newTestRegistry(t)
	p, steps := installWithTools(t, r, func(m map[string]any) {
		m["tools"] = []any{npmSpec, nodeSpec} // hello-cli first: fakenode still installs before it
	})
	if f.count() != 2 {
		t.Fatal("downloads:", f.got)
	}
	tools := r.Tools(p.Record.ID, p.Record.Version)
	if len(tools) != 2 || tools[0].Name != "fakenode" || tools[1].Name != "hello-cli" || tools[0].Reused {
		t.Fatalf("%+v", tools)
	}
	if steps[len(steps)-1] != "done::" || !strings.Contains(strings.Join(steps, " "), "running:hello-cli:done") {
		t.Fatal(steps)
	}
	path := r.ToolPath(p.Record.ID, p.Record.Version, "/usr/bin:/bin")
	if !strings.HasPrefix(path, tools[1].Bin+string(os.PathListSeparator)+tools[0].Bin) || !strings.HasSuffix(path, ":/usr/bin:/bin") {
		t.Fatal(path)
	}
	cmd := exec.Command("/bin/sh", "-c", "hello-cli")
	cmd.Env = []string{"PATH=" + path}
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "hello-cli 2.3.4" {
		t.Fatalf("%v %s", err, out)
	}
	// The permission line lists them.
	var line *PermissionLine
	for _, l := range Explain(p.Full) {
		if l.Key == "tools" {
			line = &l
		}
	}
	if line == nil || !strings.Contains(line.Detail, "hello-cli 2.3.4（npm：npm.example.com）") || !strings.Contains(line.Detail, "dl.example.com") {
		t.Fatal(line)
	}
	if err := r.Uninstall(context.Background(), p.Record.ID, false, "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.ToolsDir(p.Record.ID)); !os.IsNotExist(err) {
		t.Fatal("tools left after uninstall", err)
	}
}

// TestToolsReuseMachineCopy: where extensions do not run in a Linux sandbox (macOS, whose sandbox hides only the home
// directory, or a hub without working bubblewrap), a machine copy outside the home directory is reused. In a Linux
// sandbox the copy below (in a temporary directory, which the sandbox replaces with an empty one) would not run, so
// there it is not reused (TestToolsReuseNeedsTheSandbox, #31218).
func TestToolsReuseMachineCopy(t *testing.T) {
	noToolSandbox(t)
	f, nodeSpec, _ := toolFixtures(t)
	f.install(t)
	t.Setenv("HOME", filepath.Join(t.TempDir(), "home")) // the copy below is not in it
	mine := filepath.Join(t.TempDir(), "fakenode")
	if err := os.WriteFile(mine, []byte("#!/bin/sh\necho fakenode v1.4.2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := LookTool
	t.Cleanup(func() { LookTool = old })
	LookTool = func(name, _ string) string {
		if name == "fakenode" {
			return mine
		}
		return ""
	}
	r, _, _ := newTestRegistry(t)
	p, _ := installWithTools(t, r, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
	tools := r.Tools(p.Record.ID, p.Record.Version)
	if f.count() != 0 || len(tools) != 1 || !tools[0].Reused {
		t.Fatalf("%v %+v", f.got, tools)
	}
	if real, _ := filepath.EvalSymlinks(mine); tools[0].Path != real {
		t.Fatal(tools[0].Path)
	}
	if !within(tools[0].Bin, r.MachineToolsDir(p.Record.ID)) {
		t.Fatalf("reused tool bin %s must live under machine-tools %s", tools[0].Bin, r.MachineToolsDir(p.Record.ID))
	}
	if _, err := os.Stat(filepath.Join(r.ToolsDir(p.Record.ID), "machine-fakenode")); !os.IsNotExist(err) {
		t.Fatalf("legacy machine-fakenode dir created under tools/: %v", err)
	}
	if err := r.Uninstall(context.Background(), p.Record.ID, false, "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.MachineToolsDir(p.Record.ID)); !os.IsNotExist(err) {
		t.Fatalf("machine-tools left after uninstall: %v", err)
	}
	// Too old: installed instead.
	r2, _, _ := newTestRegistry(t)
	nodeSpec["check"] = map[string]any{"min_version": "2.0.0"}
	p, _ = installWithTools(t, r2, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
	if tools := r2.Tools(p.Record.ID, p.Record.Version); f.count() != 1 || tools[0].Reused {
		t.Fatalf("%+v", tools)
	}
}

func TestToolsChecksumFailsTheInstall(t *testing.T) {
	noMachineTools(t)
	f, nodeSpec, _ := toolFixtures(t)
	f.install(t)
	f.files[nodeURL] = []byte("not the archive")
	mirror := "https://mirror.example.com/fakenode-1.0.0.tar.gz"
	r, _, _ := newTestRegistry(t)
	ctx := context.Background()
	pkg := t.TempDir()
	writePackage(t, pkg, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
	pv, err := r.Preview(ctx, "dir:"+pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Install(ctx, pv.ID, pv.Digest, "cli")
	if !errors.Is(err, ErrTools) || !strings.Contains(err.Error(), "校验值") {
		t.Fatal(err)
	}
	if r.Get("example-notes") != nil {
		t.Fatal("installed anyway")
	}
	if _, err := os.Stat(r.ToolsDir("example-notes")); !os.IsNotExist(err) {
		t.Fatal("left tools behind", err)
	}
	// A mirror with the right file does it.
	good, _, _ := toolFixtures(t)
	f.files[mirror] = good.files[nodeURL]
	arch := nodeSpec["archive"].(map[string]any)[platform].(map[string]any)
	arch["mirrors"] = []any{mirror}
	pkg = t.TempDir()
	writePackage(t, pkg, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
	pv, err = r.Preview(ctx, "dir:"+pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Install(ctx, pv.ID, pv.Digest, "cli"); err != nil {
		t.Fatal(err)
	}
}

func TestToolsKeptAcrossUpgradeAndRollback(t *testing.T) {
	noMachineTools(t)
	f, nodeSpec, _ := toolFixtures(t)
	f.install(t)
	r, _, _ := newTestRegistry(t)
	ctx := context.Background()
	p, _ := installWithTools(t, r, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
	upgrade := func(version string) {
		t.Helper()
		pkg := t.TempDir()
		writePackage(t, pkg, func(m map[string]any) { m["version"] = version; m["tools"] = []any{nodeSpec} })
		pv, err := r.Preview(ctx, "dir:"+pkg, p.Record.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Upgrade(ctx, p.Record.ID, pv.ID, pv.Digest, "cli"); err != nil {
			t.Fatal(err)
		}
	}
	upgrade("1.3.0")
	if f.count() != 1 {
		t.Fatal("downloaded again for the same tool:", f.got)
	}
	if len(r.Tools(p.Record.ID, "1.2.0")) != 1 || len(r.Tools(p.Record.ID, "1.3.0")) != 1 {
		t.Fatal("both versions keep theirs")
	}
	upgrade("1.4.0")
	if r.Tools(p.Record.ID, "1.2.0") != nil || len(r.Tools(p.Record.ID, "1.4.0")) != 1 {
		t.Fatal("pruned with its package")
	}
	if _, err := r.Rollback(ctx, p.Record.ID, "cli"); err != nil {
		t.Fatal(err)
	}
	tools := r.Tools(p.Record.ID, "1.3.0")
	if len(tools) != 1 {
		t.Fatal("rolled back to a version without its tools")
	}
	if _, err := os.Stat(tools[0].Path); err != nil {
		t.Fatal(err)
	}
}

func TestToolsManifestRules(t *testing.T) {
	_, nodeSpec, npmSpec := toolFixtures(t)
	cases := map[string]func(m map[string]any){
		"exactly one of archive and npm": func(m map[string]any) {
			both := map[string]any{}
			for k, v := range nodeSpec {
				both[k] = v
			}
			both["npm"] = npmSpec["npm"]
			m["tools"] = []any{both}
		},
		"an https URL": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "x", "version": "1", "archive": map[string]any{platform: map[string]any{"url": "http://x.example.com/x", "sha256": strings.Repeat("a", 64)}}}}
		},
		"sha256: 64": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "x", "version": "1", "archive": map[string]any{platform: map[string]any{"url": "https://x.example.com/x", "sha256": "abc"}}}}
		},
		"which file of the archive": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "x", "version": "1", "archive": map[string]any{platform: map[string]any{"url": "https://x.example.com/x.tgz", "sha256": strings.Repeat("a", 64)}}}}
		},
		"requires \"nope\"": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "x", "version": "1", "requires": []any{"nope"}, "npm": npmSpec["npm"]}}
		},
		"go round in a circle": func(m map[string]any) {
			a := map[string]any{"name": "a", "version": "1", "requires": []any{"b"}, "npm": npmSpec["npm"]}
			b := map[string]any{"name": "b", "version": "1", "requires": []any{"a"}, "npm": npmSpec["npm"]}
			m["tools"] = []any{a, b}
		},
		"integrity": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "x", "version": "1", "npm": map[string]any{"package": "x", "version": "1.0.0", "integrity": "md5-abc"}}}
		},
		"auth.page \"login\"": func(m map[string]any) {
			m["auth"] = map[string]any{"title": "登录", "page": "login"}
		},
		"auth.title": func(m map[string]any) { m["auth"] = map[string]any{"title": ""} },
	}
	for want, change := range cases {
		m := with(t, func(m map[string]any) {
			m["runtime"] = map[string]any{"command": map[string]any{platform: "bin/notes"}}
			m["engines"] = map[string]any{"plugin_protocol": 1}
			change(m)
		})
		if _, err := Parse(m); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	m := with(t, func(m map[string]any) {
		m["runtime"] = map[string]any{"command": map[string]any{platform: "bin/notes"}}
		m["engines"] = map[string]any{"plugin_protocol": 1}
		m["tools"] = []any{nodeSpec, npmSpec}
		m["auth"] = map[string]any{"title": "登录", "description": "扫码"}
	})
	parsed, err := Parse(m)
	if err != nil {
		t.Fatal(err)
	}
	// Without tools the digest is what it was; with them, a new tool or source asks again, a new version does not.
	plain := *parsed
	plain.Tools = nil
	if Digest(&plain) == Digest(parsed) {
		t.Fatal("tools are agreed to")
	}
	newer := *parsed
	newer.Tools = append([]ToolSpec(nil), parsed.Tools...)
	newer.Tools[1].Version, newer.Tools[1].NPM = "2.4.0", &ToolNPM{Package: "@example/hello-cli", Version: "2.4.0", Integrity: parsed.Tools[1].NPM.Integrity, Registry: npmReg}
	if Digest(&newer) != Digest(parsed) || len(Added(parsed, &newer)) != 0 {
		t.Fatal("a newer version from the same place is not asked about")
	}
	if added := Added(&plain, parsed); len(added) != 1 || added[0].Key != "tools" {
		t.Fatal(added)
	}
}

func TestToolsInstallUnderSymlinkDir(t *testing.T) {
	noMachineTools(t)
	f, nodeSpec, _ := toolFixtures(t)
	f.install(t)
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "symlink-registry")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	store := newMemStore()
	r := NewRegistry(linkDir, store, rot13{}, 202611100000)
	p, _ := installWithTools(t, r, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
	tools := r.Tools(p.Record.ID, p.Record.Version)
	if len(tools) != 1 || tools[0].Name != "fakenode" || tools[0].Reused {
		t.Fatalf("%+v", tools)
	}
	if _, err := os.Stat(tools[0].Path); err != nil {
		t.Fatal(err)
	}
}

func TestToolsMachineDirLegacyMigrationAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	noToolSandbox(t)
	ctx := context.Background()

	// 1. A downloaded tool whose name starts with "machine-" stays under tools/ (not machine-tools/).
	noMachineTools(t)
	mvArchive := tgz(t, map[string]string{"machine-vision-1.0.0/bin/machine-vision*": "#!/bin/sh\necho machine-vision v1.0.0\n"})
	mvSum := sha256.Sum256(mvArchive)
	const mvURL = "https://dl.example.com/machine-vision-1.0.0.tar.gz"
	f := &fakeDownloads{files: map[string][]byte{mvURL: mvArchive}}
	f.install(t)
	mvSpec := map[string]any{
		"name": "machine-vision", "version": "1.0.0",
		"check":   map[string]any{"min_version": "1.0.0"},
		"archive": map[string]any{platform: map[string]any{"url": mvURL, "sha256": hex.EncodeToString(mvSum[:]), "path": "machine-vision-1.0.0/bin/machine-vision"}},
	}
	r, store, _ := newTestRegistry(t)
	p, _ := installWithTools(t, r, func(m map[string]any) { m["tools"] = []any{mvSpec} })
	mvTools := r.Tools(p.Record.ID, p.Record.Version)
	if len(mvTools) != 1 || mvTools[0].Reused || !within(mvTools[0].Bin, r.ToolsDir(p.Record.ID)) {
		t.Fatalf("downloaded machine-* tool must live under tools/: %+v", mvTools)
	}
	if _, err := os.Stat(r.MachineToolsDir(p.Record.ID)); !os.IsNotExist(err) {
		t.Fatalf("downloaded machine-* tool created machine-tools/: %v", err)
	}

	// 2. Legacy tools/<slot>/machine-<name>/bin link migrates into machine-tools/<slot>/<name>/bin on Load().
	hostBin := filepath.Join(t.TempDir(), "fakenode")
	if err := os.WriteFile(hostBin, []byte("#!/bin/sh\necho fakenode v1.4.2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostBin, _ = filepath.EvalSymlinks(hostBin)
	const legacySlot = "legacy-ext"
	legacyDir := filepath.Join(r.toolsDir(legacySlot), "machine-fakenode")
	legacyBin := filepath.Join(legacyDir, "bin")
	if err := os.MkdirAll(legacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostBin, filepath.Join(legacyBin, "fakenode")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.toolsDir(legacySlot), "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyMeta, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.4.2", Reused: true, Bin: legacyBin, Path: hostBin}})
	if err := os.WriteFile(r.toolsVersionFile(legacySlot, "1.0.0"), legacyMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	// 2b. Restart-safe cleanup: if a prior run crashed after rewriting versions/1.0.0.json but before removing
	// tools/<slot>/machine-fakenode/, the next Load() still deletes the leftover legacy directory.
	const crashedSlot = "crashed-migrate-ext"
	crashedLegacyDir := filepath.Join(r.toolsDir(crashedSlot), "machine-fakenode")
	crashedLegacyBin := filepath.Join(crashedLegacyDir, "bin")
	if err := os.MkdirAll(crashedLegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostBin, filepath.Join(crashedLegacyBin, "fakenode")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.toolsDir(crashedSlot), "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	crashedMeta, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.4.2", Reused: true, Bin: r.machineToolBin(crashedSlot, "fakenode", hostBin), Path: hostBin}})
	if err := os.WriteFile(r.toolsVersionFile(crashedSlot, "1.0.0"), crashedMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Restored/relocated record from another runtime root also migrates to the local machine-tools dir and
	// cleans any matching local legacy directory.
	const restoredSlot = "restored-ext"
	restoredLegacyDir := filepath.Join(r.toolsDir(restoredSlot), "machine-fakenode")
	if err := os.MkdirAll(filepath.Join(restoredLegacyDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostBin, filepath.Join(restoredLegacyDir, "bin", "fakenode")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.toolsDir(restoredSlot), "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	otherRootBin := filepath.Join(string(filepath.Separator), "other-host", "extensions", "tools", restoredSlot, "machine-fakenode", "bin")
	restoredMeta, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.4.2", Reused: true, Bin: otherRootBin, Path: hostBin}})
	if err := os.WriteFile(r.toolsVersionFile(restoredSlot, "1.0.0"), restoredMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Tampered legacy link (wrong target) AND non-symlink replacement are left untouched for CheckReusedTools.
	const tamperedSlot = "tampered-ext"
	otherBin := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(otherBin, []byte("#!/bin/sh\necho other\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tamperedLegacyBin := filepath.Join(r.toolsDir(tamperedSlot), "machine-fakenode", "bin")
	if err := os.MkdirAll(tamperedLegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherBin, filepath.Join(tamperedLegacyBin, "fakenode")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.toolsDir(tamperedSlot), "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	tamperedMeta, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.4.2", Reused: true, Bin: tamperedLegacyBin, Path: hostBin}})
	if err := os.WriteFile(r.toolsVersionFile(tamperedSlot, "1.0.0"), tamperedMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	const regularSlot = "regular-tampered-ext"
	regularLegacyBin := filepath.Join(r.toolsDir(regularSlot), "machine-fakenode", "bin")
	if err := os.MkdirAll(regularLegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regularLegacyBin, "fakenode"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.toolsDir(regularSlot), "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	regularMeta, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.4.2", Reused: true, Bin: regularLegacyBin, Path: hostBin}})
	if err := os.WriteFile(r.toolsVersionFile(regularSlot, "1.0.0"), regularMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	// 5. A legacy directory containing .done is never removed.
	const doneSlot = "done-ext"
	doneLegacyDir := filepath.Join(r.toolsDir(doneSlot), "machine-fakenode")
	doneLegacyBin := filepath.Join(doneLegacyDir, "bin")
	if err := os.MkdirAll(doneLegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostBin, filepath.Join(doneLegacyBin, "fakenode")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(doneLegacyDir, ".done"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.toolsDir(doneSlot), "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	doneMeta, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.4.2", Reused: true, Bin: doneLegacyBin, Path: hostBin}})
	if err := os.WriteFile(r.toolsVersionFile(doneSlot, "1.0.0"), doneMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	rReload := NewRegistry(r.dir, store, rot13{}, 202611100000)
	if err := rReload.Load(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify downloaded machine-vision tool survived Load intact.
	if got := rReload.Tools(p.Record.ID, p.Record.Version); len(got) != 1 || got[0].Bin != mvTools[0].Bin {
		t.Fatalf("downloaded machine-* tool changed on Load: %+v", got)
	}
	// Verify legacy slot migrated and legacyDir removed.
	gotLegacy := rReload.Tools(legacySlot, "1.0.0")
	wantLegacyBin := rReload.machineToolBin(legacySlot, "fakenode", hostBin)
	if len(gotLegacy) != 1 || gotLegacy[0].Bin != wantLegacyBin {
		t.Fatalf("legacy tool did not migrate: %+v (want bin %s)", gotLegacy, wantLegacyBin)
	}
	if target, err := os.Readlink(filepath.Join(wantLegacyBin, "fakenode")); err != nil || target != hostBin {
		t.Fatalf("migrated symlink = %q (%v), want %q", target, err, hostBin)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy machine-fakenode dir still present: %v", err)
	}
	if err := rReload.CheckReusedTools(legacySlot, "1.0.0", nil); err != nil {
		t.Fatalf("migrated tool check failed: %v", err)
	}
	// Verify restart-safe cleanup removed leftover legacy dir for an already-migrated version record.
	if _, err := os.Stat(crashedLegacyDir); !os.IsNotExist(err) {
		t.Fatalf("crashed-migration legacy dir still present: %v", err)
	}
	// Verify restored/relocated slot migrated and removed local legacy dir too.
	gotRestored := rReload.Tools(restoredSlot, "1.0.0")
	if len(gotRestored) != 1 || gotRestored[0].Bin != rReload.machineToolBin(restoredSlot, "fakenode", hostBin) {
		t.Fatalf("restored tool did not migrate: %+v", gotRestored)
	}
	if _, err := os.Stat(restoredLegacyDir); !os.IsNotExist(err) {
		t.Fatalf("relocated legacy dir still present: %v", err)
	}
	if err := rReload.CheckReusedTools(restoredSlot, "1.0.0", nil); err != nil {
		t.Fatalf("restored tool check failed: %v", err)
	}
	// Verify tampered legacy link and non-symlink replacement stayed untouched and fail CheckReusedTools.
	if got := rReload.Tools(tamperedSlot, "1.0.0"); len(got) != 1 || got[0].Bin != tamperedLegacyBin {
		t.Fatalf("tampered legacy tool should not migrate: %+v", got)
	}
	if err := rReload.CheckReusedTools(tamperedSlot, "1.0.0", nil); err == nil {
		t.Fatal("tampered legacy tool passed CheckReusedTools")
	}
	if got := rReload.Tools(regularSlot, "1.0.0"); len(got) != 1 || got[0].Bin != regularLegacyBin {
		t.Fatalf("non-symlink legacy tool should not migrate: %+v", got)
	}
	if err := rReload.CheckReusedTools(regularSlot, "1.0.0", nil); err == nil {
		t.Fatal("non-symlink legacy tool passed CheckReusedTools")
	}
	// Verify .done directory was preserved.
	if _, err := os.Stat(filepath.Join(doneLegacyDir, ".done")); err != nil {
		t.Fatalf(".done legacy dir should not be deleted: %v", err)
	}

	// 6. pruneTools cleans unused machine-tools entries and removes empty machine-tools/<slot>.
	rReload.pruneTools(legacySlot)
	if _, err := os.Stat(rReload.machineToolsDir(legacySlot)); !os.IsNotExist(err) {
		t.Fatalf("pruneTools did not remove empty machine-tools dir: %v", err)
	}

	// 7. Failed install (tool 1 reused, tool 2 checksum mismatch) cleans up machine-tools/<slot>.
	f2, nodeSpec, npmSpec := toolFixtures(t)
	f2.files[npmReg+"/@example/hello-cli/-/hello-cli-2.3.4.tgz"] = []byte("corrupted")
	f2.install(t)
	t.Setenv("HOME", filepath.Join(t.TempDir(), "home"))
	oldLook := LookTool
	t.Cleanup(func() { LookTool = oldLook })
	LookTool = func(name, _ string) string {
		if name == "fakenode" {
			return hostBin
		}
		return ""
	}
	rFail, _, _ := newTestRegistry(t)
	pkg := t.TempDir()
	writePackage(t, pkg, func(m map[string]any) { m["tools"] = []any{nodeSpec, npmSpec} })
	pv, err := rFail.Preview(ctx, "dir:"+pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rFail.Install(ctx, pv.ID, pv.Digest, "cli"); !errors.Is(err, ErrTools) {
		t.Fatalf("expected ErrTools, got %v", err)
	}
	if _, err := os.Stat(rFail.MachineToolsDir("example-notes")); !os.IsNotExist(err) {
		t.Fatalf("failed install left machine-tools behind: %v", err)
	}

	// 8. Upgrading to a different host tool path uses a distinct hashed directory, so a failed upgrade or rollback
	// never clobbers the previous version's symlink.
	hostBin2 := filepath.Join(t.TempDir(), "fakenode")
	if err := os.WriteFile(hostBin2, []byte("#!/bin/sh\necho fakenode v2.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostBin2, _ = filepath.EvalSymlinks(hostBin2)
	rUpg, _, _ := newTestRegistry(t)
	curHost := hostBin
	LookTool = func(name, _ string) string {
		if name == "fakenode" {
			return curHost
		}
		return ""
	}
	p1, _ := installWithTools(t, rUpg, func(m map[string]any) { m["version"] = "1.2.0"; m["tools"] = []any{nodeSpec} })
	v1Tools := rUpg.Tools(p1.Record.ID, "1.2.0")
	if len(v1Tools) != 1 || !v1Tools[0].Reused {
		t.Fatalf("v1 tools: %+v", v1Tools)
	}
	// Failed upgrade with a second host binary must keep v1's link intact and prune v2's.
	curHost = hostBin2
	badPkg := t.TempDir()
	writePackage(t, badPkg, func(m map[string]any) { m["version"] = "1.3.0"; m["tools"] = []any{nodeSpec, npmSpec} })
	pvBad, err := rUpg.Preview(ctx, "dir:"+badPkg, p1.Record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rUpg.Upgrade(ctx, p1.Record.ID, pvBad.ID, pvBad.Digest, "cli"); !errors.Is(err, ErrTools) {
		t.Fatalf("expected ErrTools on failed upgrade, got %v", err)
	}
	if err := rUpg.CheckReusedTools(p1.Record.ID, "1.2.0", nil); err != nil {
		t.Fatalf("failed upgrade broke v1 reused tool: %v", err)
	}
	// Successful upgrade to hostBin2 then Rollback to v1 keeps v1 usable and prunes hostBin2's link.
	goodPkg := t.TempDir()
	writePackage(t, goodPkg, func(m map[string]any) { m["version"] = "1.3.0"; m["tools"] = []any{nodeSpec} })
	pvGood, err := rUpg.Preview(ctx, "dir:"+goodPkg, p1.Record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rUpg.Upgrade(ctx, p1.Record.ID, pvGood.ID, pvGood.Digest, "cli"); err != nil {
		t.Fatal(err)
	}
	v2Tools := rUpg.Tools(p1.Record.ID, "1.3.0")
	if len(v2Tools) != 1 || v2Tools[0].Bin == v1Tools[0].Bin || v2Tools[0].Path != hostBin2 {
		t.Fatalf("v2 should use a distinct hashed machine-tools bin: v1=%+v v2=%+v", v1Tools, v2Tools)
	}
	if _, err := rUpg.Rollback(ctx, p1.Record.ID, "cli"); err != nil {
		t.Fatal(err)
	}
	if err := rUpg.CheckReusedTools(p1.Record.ID, "1.2.0", nil); err != nil {
		t.Fatalf("rollback broke v1 reused tool: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(v2Tools[0].Bin)); !os.IsNotExist(err) {
		t.Fatalf("rollback did not prune v2 machine-tools dir: %v", err)
	}
}

func TestToolsReusedRollbackCompat(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	noToolSandbox(t)
	ctx := context.Background()

	makeHostBin := func(name string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho "+name+" v1.4.2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		real, _ := filepath.EvalSymlinks(p)
		return real
	}
	hostBin1 := makeHostBin("fakenode")
	hostBin2 := makeHostBin("fakenode")

	t.Run("LegacyReusedTools defers Load migration and writes legacy layout on Install", func(t *testing.T) {
		r, store, _ := newTestRegistry(t)
		const slot = "deferred-ext"
		legacyDir := filepath.Join(r.toolsDir(slot), "machine-fakenode")
		legacyBin := filepath.Join(legacyDir, "bin")
		if err := os.MkdirAll(legacyBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(hostBin1, filepath.Join(legacyBin, "fakenode")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir(slot), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: legacyBin, Path: hostBin1}})
		if err := os.WriteFile(r.toolsVersionFile(slot, "1.0.0"), raw, 0o644); err != nil {
			t.Fatal(err)
		}

		deferred := NewRegistry(r.dir, store, rot13{}, 202611100000)
		deferred.LegacyReusedTools = func() bool { return true }
		if err := deferred.Load(ctx); err != nil {
			t.Fatal(err)
		}
		if got := deferred.Tools(slot, "1.0.0"); len(got) != 1 || got[0].Bin != legacyBin {
			t.Fatalf("deferred Load should keep legacy bin %s, got %+v", legacyBin, got)
		}
		if _, err := os.Lstat(filepath.Join(legacyBin, "fakenode")); err != nil {
			t.Fatalf("deferred Load removed legacy symlink: %v", err)
		}
		if err := deferred.CheckReusedTools(slot, "1.0.0", nil); err != nil {
			t.Fatalf("deferred legacy reused tool should still pass CheckReusedTools: %v", err)
		}

		// Installing a new extension during unconfirmed probation also writes under tools/<slot>/ (never machine-tools/).
		t.Setenv("HOME", filepath.Join(t.TempDir(), "home"))
		f, nodeSpec, _ := toolFixtures(t)
		f.install(t)
		oldLook := LookTool
		t.Cleanup(func() { LookTool = oldLook })
		LookTool = func(name, _ string) string {
			if name == "fakenode" {
				return hostBin1
			}
			return ""
		}
		installed, _ := installWithTools(t, deferred, func(m map[string]any) { m["tools"] = []any{nodeSpec} })
		instTools := deferred.Tools(installed.Record.ID, installed.Record.Version)
		wantInstBin := deferred.legacyReusedToolBin(installed.Record.StorageKey(), "fakenode", hostBin1)
		if len(instTools) != 1 || !instTools[0].Reused || instTools[0].Bin != wantInstBin {
			t.Fatalf("probation install should write legacy bin %s, got %+v", wantInstBin, instTools)
		}
		if _, err := os.Stat(deferred.MachineToolsDir(installed.Record.ID)); !os.IsNotExist(err) {
			t.Fatalf("probation install created machine-tools/: %v", err)
		}
		if err := deferred.CheckReusedTools(installed.Record.ID, installed.Record.Version, nil); err != nil {
			t.Fatalf("probation install CheckReusedTools failed: %v", err)
		}

		// Once unconfirmed state clears, Load migrates BOTH unhashed and hashed legacy dirs into machine-tools/.
		confirmed := NewRegistry(r.dir, store, rot13{}, 202611100000)
		confirmed.LegacyReusedTools = func() bool { return false }
		if err := confirmed.Load(ctx); err != nil {
			t.Fatal(err)
		}
		wantBin := confirmed.machineToolBin(slot, "fakenode", hostBin1)
		if got := confirmed.Tools(slot, "1.0.0"); len(got) != 1 || got[0].Bin != wantBin {
			t.Fatalf("confirmed Load should migrate %s to %s, got %+v", slot, wantBin, got)
		}
		wantInstMigrated := confirmed.machineToolBin(installed.Record.StorageKey(), "fakenode", hostBin1)
		if got := confirmed.Tools(installed.Record.ID, installed.Record.Version); len(got) != 1 || got[0].Bin != wantInstMigrated {
			t.Fatalf("confirmed Load should migrate probation install to %s, got %+v", wantInstMigrated, got)
		}
		if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
			t.Fatalf("confirmed Load left unhashed legacyDir behind: %v", err)
		}
		if _, err := os.Stat(filepath.Dir(wantInstBin)); !os.IsNotExist(err) {
			t.Fatalf("confirmed Load left hashed legacyDir behind: %v", err)
		}
	})

	t.Run("Multi-version revert preserves both targets and round-trips cleanly", func(t *testing.T) {
		r, _, _ := newTestRegistry(t)
		const multiSlot = "multi-ext"
		bin1 := r.machineToolBin(multiSlot, "fakenode", hostBin1)
		bin2 := r.machineToolBin(multiSlot, "fakenode", hostBin2)
		if err := relink(filepath.Join(bin1, "fakenode"), hostBin1); err != nil {
			t.Fatal(err)
		}
		if err := relink(filepath.Join(bin2, "fakenode"), hostBin2); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir(multiSlot), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		for ver, spec := range map[string]ResolvedTool{
			"1.2.0":  {Name: "fakenode", Version: "1.0.0", Reused: true, Bin: bin1, Path: hostBin1},
			"1.10.0": {Name: "fakenode", Version: "2.0.0", Reused: true, Bin: bin2, Path: hostBin2},
		} {
			raw, _ := json.Marshal([]ResolvedTool{spec})
			if err := os.WriteFile(r.toolsVersionFile(multiSlot, ver), raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}

		// A regular file inside machine-tools/<slot>/ (with versions/ present) must never be deleted.
		strayRegular := filepath.Join(r.machineToolsDir(multiSlot), "user-extra", "note.txt")
		if err := os.MkdirAll(filepath.Dir(strayRegular), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(strayRegular, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Missing host binary still reverts metadata and deletes dangling machine-tools symlink.
		const goneSlot = "gone-host-ext"
		gonePath := filepath.Join(t.TempDir(), "gone-fakenode")
		goneMBin := r.machineToolBin(goneSlot, "fakenode", gonePath)
		if err := relink(filepath.Join(goneMBin, "fakenode"), gonePath); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir(goneSlot), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		goneRaw, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: goneMBin, Path: gonePath}})
		if err := os.WriteFile(r.toolsVersionFile(goneSlot, "1.0.0"), goneRaw, 0o644); err != nil {
			t.Fatal(err)
		}

		// Orphaned symlink-only machine-tools/<slot> (no versions/) is cleaned; one with a regular file is kept.
		orphanLinkDir := filepath.Join(r.machineToolsDir("orphan-link"), "fakenode-0123456789ab", "bin")
		if err := relink(filepath.Join(orphanLinkDir, "fakenode"), hostBin1); err != nil {
			t.Fatal(err)
		}
		orphanFileDir := filepath.Join(r.machineToolsDir("orphan-regular"), "keep-me")
		if err := os.MkdirAll(orphanFileDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(orphanFileDir, "note.txt"), []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := RevertReusedToolsToLegacy(r.dir); err != nil {
			t.Fatalf("clean RevertReusedToolsToLegacy returned error: %v", err)
		}

		// Both retained versions keep their distinct host targets under tools/<slot>/ and BOTH pass CheckReusedTools.
		wantLegacy1 := r.legacyReusedToolBin(multiSlot, "fakenode", hostBin1)
		wantLegacy2 := r.legacyReusedToolBin(multiSlot, "fakenode", hostBin2)
		if got := r.Tools(multiSlot, "1.2.0"); len(got) != 1 || got[0].Bin != wantLegacy1 {
			t.Fatalf("multiSlot 1.2.0 bin = %+v, want %s", got, wantLegacy1)
		}
		if got := r.Tools(multiSlot, "1.10.0"); len(got) != 1 || got[0].Bin != wantLegacy2 {
			t.Fatalf("multiSlot 1.10.0 bin = %+v, want %s", got, wantLegacy2)
		}
		if err := r.CheckReusedTools(multiSlot, "1.2.0", nil); err != nil {
			t.Fatalf("multiSlot 1.2.0 CheckReusedTools failed after revert: %v", err)
		}
		if err := r.CheckReusedTools(multiSlot, "1.10.0", nil); err != nil {
			t.Fatalf("multiSlot 1.10.0 CheckReusedTools failed after revert: %v", err)
		}
		// Both hashed machine-tools subdirs were removed while the stray regular file survived.
		if _, err := os.Stat(filepath.Dir(bin1)); !os.IsNotExist(err) {
			t.Fatalf("bin1 machine-tools entry not removed: %v", err)
		}
		if _, err := os.Stat(filepath.Dir(bin2)); !os.IsNotExist(err) {
			t.Fatalf("bin2 machine-tools entry not removed: %v", err)
		}
		if _, err := os.Stat(strayRegular); err != nil {
			t.Fatalf("regular file under machine-tools/<slot> with versions/ was deleted: %v", err)
		}

		// Verify goneSlot reverted metadata, deleted dangling machine-tools entry, and fails CheckReusedTools.
		wantGoneLegacy := r.legacyReusedToolBin(goneSlot, "fakenode", gonePath)
		if got := r.Tools(goneSlot, "1.0.0"); len(got) != 1 || got[0].Bin != wantGoneLegacy {
			t.Fatalf("goneSlot should revert bin to %s, got %+v", wantGoneLegacy, got)
		}
		if _, err := os.Stat(r.machineToolsDir(goneSlot)); !os.IsNotExist(err) {
			t.Fatalf("goneSlot dangling machine-tools dir not removed: %v", err)
		}
		if err := r.CheckReusedTools(goneSlot, "1.0.0", nil); err == nil {
			t.Fatal("goneSlot should fail CheckReusedTools")
		}

		// Verify orphan cleanup.
		if _, err := os.Stat(r.machineToolsDir("orphan-link")); !os.IsNotExist(err) {
			t.Fatalf("orphan symlink-only machine-tools dir not removed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(orphanFileDir, "note.txt")); err != nil {
			t.Fatalf("orphan dir with regular file should be preserved: %v", err)
		}

		// Symlinked machine-tools/<slot> must NEVER be followed to delete symlinks outside the registry.
		outsideVictimDir := t.TempDir()
		outsideLink := filepath.Join(outsideVictimDir, "victim-link")
		if err := os.Symlink(hostBin1, outsideLink); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.dir, "machine-tools"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideVictimDir, filepath.Join(r.dir, "machine-tools", "sym-slot")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir("sym-slot"), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := RevertReusedToolsToLegacy(r.dir); err != nil {
			t.Fatalf("RevertReusedToolsToLegacy with symlinked machine-tools slot: %v", err)
		}
		if _, err := os.Lstat(outsideLink); err != nil {
			t.Fatalf("RevertReusedToolsToLegacy followed symlinked machine-tools/<slot> and deleted outside link: %v", err)
		}

		// Round-trip back to machine-tools via MigrateReusedToolsInDir: BOTH versions migrate and BOTH legacy dirs go.
		MigrateReusedToolsInDir(r.dir)
		if got := r.Tools(multiSlot, "1.2.0"); len(got) != 1 || got[0].Bin != bin1 {
			t.Fatalf("round-trip migrate 1.2.0 bin = %+v, want %s", got, bin1)
		}
		if got := r.Tools(multiSlot, "1.10.0"); len(got) != 1 || got[0].Bin != bin2 {
			t.Fatalf("round-trip migrate 1.10.0 bin = %+v, want %s", got, bin2)
		}
		if err := r.CheckReusedTools(multiSlot, "1.2.0", nil); err != nil {
			t.Fatalf("round-trip 1.2.0 CheckReusedTools failed: %v", err)
		}
		if err := r.CheckReusedTools(multiSlot, "1.10.0", nil); err != nil {
			t.Fatalf("round-trip 1.10.0 CheckReusedTools failed: %v", err)
		}
		for _, legacyBin := range []string{wantLegacy1, wantLegacy2} {
			if _, err := os.Stat(filepath.Dir(legacyBin)); !os.IsNotExist(err) {
				t.Fatalf("round-trip migrate left legacy dir %s behind: %v", filepath.Dir(legacyBin), err)
			}
		}
	})

	t.Run("Revert returns error on tampered link, .done collision, or corrupt metadata", func(t *testing.T) {
		r, _, _ := newTestRegistry(t)

		// 1. .done collision in hashed legacy dir is refused and returns error.
		const doneSlot = "done-collision-ext"
		doneMBin := r.machineToolBin(doneSlot, "fakenode", hostBin1)
		if err := relink(filepath.Join(doneMBin, "fakenode"), hostBin1); err != nil {
			t.Fatal(err)
		}
		doneLegacyDir := r.legacyReusedToolDir(doneSlot, "fakenode", hostBin1)
		if err := os.MkdirAll(doneLegacyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(doneLegacyDir, ".done"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir(doneSlot), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		doneRaw, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: doneMBin, Path: hostBin1}})
		if err := os.WriteFile(r.toolsVersionFile(doneSlot, "1.0.0"), doneRaw, 0o644); err != nil {
			t.Fatal(err)
		}

		// 2. Tampered machine-tools link (pointing elsewhere) is refused and returns error.
		const tamperedSlot = "tampered-machine-ext"
		tampMBin := r.machineToolBin(tamperedSlot, "fakenode", hostBin1)
		if err := relink(filepath.Join(tampMBin, "fakenode"), hostBin2); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir(tamperedSlot), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		tampRaw, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: tampMBin, Path: hostBin1}})
		if err := os.WriteFile(r.toolsVersionFile(tamperedSlot, "1.0.0"), tampRaw, 0o644); err != nil {
			t.Fatal(err)
		}

		// 3. Corrupt JSON metadata returns error and preserves machine-tools dir.
		const corruptSlot = "corrupt-ext"
		corruptMBin := r.machineToolBin(corruptSlot, "fakenode", hostBin1)
		if err := relink(filepath.Join(corruptMBin, "fakenode"), hostBin1); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r.toolsDir(corruptSlot), "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.toolsVersionFile(corruptSlot, "1.0.0"), []byte("{corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}

		err := RevertReusedToolsToLegacy(r.dir)
		if err == nil {
			t.Fatal("expected error for .done collision, tampered link, and corrupt metadata")
		}
		for _, wantSub := range []string{".done", "does not match", "parse"} {
			if !strings.Contains(err.Error(), wantSub) {
				t.Errorf("error %q missing %q", err.Error(), wantSub)
			}
		}
		if got := r.Tools(doneSlot, "1.0.0"); len(got) != 1 || got[0].Bin != doneMBin {
			t.Fatalf("doneSlot should stay at %s, got %+v", doneMBin, got)
		}
		if got := r.Tools(tamperedSlot, "1.0.0"); len(got) != 1 || got[0].Bin != tampMBin {
			t.Fatalf("tamperedSlot should stay at %s, got %+v", tampMBin, got)
		}
		if err := r.CheckReusedTools(tamperedSlot, "1.0.0", nil); err == nil {
			t.Fatal("tamperedSlot passed CheckReusedTools after failed revert")
		}
		if _, statErr := os.Lstat(filepath.Join(corruptMBin, "fakenode")); statErr != nil {
			t.Fatalf("corruptSlot machine-tools link should be preserved: %v", statErr)
		}
	})

	t.Run("Runtime helpers cover extensions, plugins, managers and skip symlinks", func(t *testing.T) {
		home := t.TempDir()
		extRoot := filepath.Join(home, "extensions")
		mgrExtRoot := filepath.Join(home, "managers", "assistant", "extensions")
		mgrPluginRoot := filepath.Join(home, "managers", "custom", "plugins")
		outsideDir := t.TempDir()
		seedLegacy := func(dir, slot string) string {
			t.Helper()
			r := &Registry{dir: dir}
			legacyBin := filepath.Join(r.toolsDir(slot), "machine-fakenode", "bin")
			if err := relink(filepath.Join(legacyBin, "fakenode"), hostBin1); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(r.toolsDir(slot), "versions"), 0o755); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal([]ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: legacyBin, Path: hostBin1}})
			if err := os.WriteFile(r.toolsVersionFile(slot, "1.0.0"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			return legacyBin
		}
		seedLegacy(extRoot, "hub-ext")
		seedLegacy(mgrExtRoot, "mgr-ext")
		seedLegacy(mgrPluginRoot, "plugin-ext")
		outsideLegacy := seedLegacy(filepath.Join(outsideDir, "extensions"), "outside-ext")

		// Symlinked plugins -> extensions and symlinked managers/linked -> outsideDir must be skipped.
		if err := os.Symlink("extensions", filepath.Join(home, "plugins")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(home, "managers", "linked")); err != nil {
			t.Fatal(err)
		}

		// Hub-scoped helpers touch Hub + managers/assistant only, never independent managers/custom (e.g. keep_own_build).
		MigrateHubReusedTools(home)
		for _, tc := range []struct {
			dir, slot string
		}{{extRoot, "hub-ext"}, {mgrExtRoot, "mgr-ext"}} {
			r := &Registry{dir: tc.dir}
			want := r.machineToolBin(tc.slot, "fakenode", hostBin1)
			if got := r.Tools(tc.slot, "1.0.0"); len(got) != 1 || got[0].Bin != want {
				t.Fatalf("MigrateHubReusedTools %s: got %+v, want %s", tc.slot, got, want)
			}
		}
		if got := (&Registry{dir: mgrPluginRoot}).Tools("plugin-ext", "1.0.0"); len(got) != 1 || !strings.HasPrefix(got[0].Bin, filepath.Join(mgrPluginRoot, "tools")) {
			t.Fatalf("MigrateHubReusedTools must not mutate independent manager: %+v", got)
		}
		if err := RevertHubReusedToolsToLegacy(home); err != nil {
			t.Fatalf("RevertHubReusedToolsToLegacy: %v", err)
		}
		for _, tc := range []struct {
			dir, slot string
		}{{extRoot, "hub-ext"}, {mgrExtRoot, "mgr-ext"}} {
			r := &Registry{dir: tc.dir}
			if _, err := os.Stat(filepath.Join(tc.dir, "machine-tools")); !os.IsNotExist(err) {
				t.Fatalf("RevertHubReusedToolsToLegacy left machine-tools in %s: %v", tc.dir, err)
			}
			if err := r.CheckReusedTools(tc.slot, "1.0.0", nil); err != nil {
				t.Fatalf("CheckReusedTools after Hub revert (%s): %v", tc.slot, err)
			}
		}

		MigrateRuntimeReusedTools(home)
		for _, tc := range []struct {
			dir, slot string
		}{{extRoot, "hub-ext"}, {mgrExtRoot, "mgr-ext"}, {mgrPluginRoot, "plugin-ext"}} {
			r := &Registry{dir: tc.dir}
			want := r.machineToolBin(tc.slot, "fakenode", hostBin1)
			if got := r.Tools(tc.slot, "1.0.0"); len(got) != 1 || got[0].Bin != want {
				t.Fatalf("MigrateRuntimeReusedTools %s: got %+v, want %s", tc.slot, got, want)
			}
		}
		// Symlinked outside manager must NOT be touched.
		if got := (&Registry{dir: filepath.Join(outsideDir, "extensions")}).Tools("outside-ext", "1.0.0"); len(got) != 1 || got[0].Bin != outsideLegacy {
			t.Fatalf("symlinked manager was modified: %+v", got)
		}

		// RevertRuntimeReusedToolsToLegacy restores all real roots into tools/<slot>/ and removes machine-tools/.
		if err := RevertRuntimeReusedToolsToLegacy(home); err != nil {
			t.Fatalf("RevertRuntimeReusedToolsToLegacy: %v", err)
		}
		for _, tc := range []struct {
			dir, slot string
		}{{extRoot, "hub-ext"}, {mgrExtRoot, "mgr-ext"}, {mgrPluginRoot, "plugin-ext"}} {
			r := &Registry{dir: tc.dir}
			want := r.legacyReusedToolBin(tc.slot, "fakenode", hostBin1)
			if got := r.Tools(tc.slot, "1.0.0"); len(got) != 1 || got[0].Bin != want {
				t.Fatalf("RevertRuntimeReusedToolsToLegacy %s: got %+v, want %s", tc.slot, got, want)
			}
			if err := r.CheckReusedTools(tc.slot, "1.0.0", nil); err != nil {
				t.Fatalf("CheckReusedTools after runtime revert (%s): %v", tc.slot, err)
			}
			if _, err := os.Stat(filepath.Join(tc.dir, "machine-tools")); !os.IsNotExist(err) {
				t.Fatalf("machine-tools root left in %s: %v", tc.dir, err)
			}
		}
	})
}
