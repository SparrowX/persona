package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// Pure Kiro companion discovery, argv, and backoff state-machine tests live in
// server/internal/node/agentexec/light/{discovery_test.go,companion_test.go,supervisor_test.go}.
// The tests below cover RuntimeHost wiring, peer-registry takeover, and root executable lookup.

// configureKiroBridge configures per-host Kiro companion test hooks without package-level globals.
func configureKiroBridge(t *testing.T, host *RuntimeHost, findBin func() string, cmd func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error), opts ...light.CompanionOption) {
	t.Helper()
	t.Setenv("PERSONA_BUILTIN_KIRO", "")
	b := host.kiro()
	b.mu.Lock()
	b.findBin = findBin
	b.command = cmd
	b.opts = opts
	b.mu.Unlock()
}

func kiroHello(t *testing.T, ctx context.Context, host *RuntimeHost, instance string) (func(), <-chan error) {
	t.Helper()
	client, hello := startOpencodeHello(t, ctx, host, kiroRuntimeID, instance)
	return func() { _ = client.Close() }, hello
}

func TestFindKiroExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable mode fixture")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	localBin := filepath.Join(home, ".local", "bin", "kiro-cli")
	envBin := filepath.Join(dir, "custom-kiro")
	altBin := filepath.Join(dir, "alt-kiro")
	for _, p := range []string{localBin, envBin, altBin} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(dir, "empty-path"))
	t.Setenv("PERSONA_KIRO_BIN", envBin)
	t.Setenv("KIRO_BIN", altBin)
	if got := findKiroExecutable(); got != envBin {
		t.Fatalf("PERSONA_KIRO_BIN: got %q, want %q", got, envBin)
	}
	t.Setenv("PERSONA_KIRO_BIN", "")
	if got := findKiroExecutable(); got != altBin {
		t.Fatalf("KIRO_BIN: got %q, want %q", got, altBin)
	}
	t.Setenv("KIRO_BIN", "")
	if got := findKiroExecutable(); got != localBin {
		t.Fatalf("~/.local/bin/kiro-cli: got %q, want %q", got, localBin)
	}
}

// Without kiro-cli, or with PERSONA_BUILTIN_KIRO=0, the node starts nothing.
func TestKiroBridgeStartsNothingWithoutKiroOrWhenSwitchedOff(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, host *RuntimeHost){
		"no kiro-cli": func(t *testing.T, host *RuntimeHost) {
			host.kiro().mu.Lock()
			host.kiro().findBin = func() string { return "" }
			host.kiro().mu.Unlock()
		},
		"switch off": func(t *testing.T, _ *RuntimeHost) { t.Setenv("PERSONA_BUILTIN_KIRO", "0") },
	} {
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			synctest.Test(t, func(t *testing.T) {
				host := testRuntimeHost(t, "test", "runtime.sock")
				configureKiroBridge(t, host, func() string { return "kiro-cli" }, func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
					started <- struct{}{}
					return nil, errors.New("should not start")
				})
				setup(t, host)
				host.setKiroBridge(true)
				defer host.setKiroBridge(false)
				synctest.Wait()
				select {
				case <-started:
					t.Fatal("the built-in Kiro companion started")
				default:
				}
			})
		})
	}
}

// An external companion already connected keeps the built-in one from starting; once it leaves, the built-in starts.
func TestKiroBridgeLeavesExternalCompanionAlone(t *testing.T) {
	start := make(chan struct{}, 1)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		configureKiroBridge(t, host, func() string { return "kiro-cli" }, func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
			start <- struct{}{}
			return nil, errors.New("test companion")
		})
		leave, hello := kiroHello(t, ctx, host, "external")
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		host.setKiroBridge(true)
		defer host.setKiroBridge(false)
		synctest.Wait()
		select {
		case <-start:
			t.Fatal("started while an external Kiro companion was connected")
		default:
		}
		leave()
		select {
		case <-start:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("the built-in Kiro companion did not start after the external one left")
		}
	})
}

// The node supervises the companion, an external one takes over (the built-in stops and its connection closes), and
// the built-in comes back once the external one disconnects.
func TestKiroBridgeSupervisesAndYieldsToExternal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	marks := filepath.Join(t.TempDir(), "starts")
	instances := make(chan string, 4)
	var probes atomic.Int32

	n, _ := runtimeNode(t)
	configureKiroBridge(t, n.runtimeHost,
		func() string {
			probes.Add(1)
			return "/opt/agent/bin/kiro-cli"
		},
		func(ctx context.Context, rh *RuntimeHost, kiroBin, instance string) (*exec.Cmd, error) {
			instances <- instance
			return markedUntilTerm(marks, kiroBin), nil
		},
		light.WithCompanionTimings(10*time.Millisecond, 0, 0, 10*time.Millisecond, 0, 0),
	)
	n.runtimeHost.setKiroBridge(true)
	defer n.runtimeHost.setKiroBridge(false)

	builtinInstance := <-instances
	waitFor(t, "built-in Kiro companion started", func() bool { return len(starts(marks)) == 1 })
	if got := starts(marks); got[0] != "/opt/agent/bin/kiro-cli" {
		t.Fatalf("unexpected kiro-cli: %v", got)
	}
	caps := map[string]any{"start": true, "send": true, "interrupt": true}
	builtin := dialRuntime(t, n, map[string]any{"runtime": "kiro", "name": "Kiro CLI", "launcher": "kiro", "instance": builtinInstance, "caps": caps})
	defer builtin.conn.Close()
	waitFor(t, "built-in hello noted", func() bool {
		n.runtimeHost.kiro().mu.Lock()
		defer n.runtimeHost.kiro().mu.Unlock()
		return n.runtimeHost.kiro().hello.received
	})

	external := dialRuntime(t, n, map[string]any{"runtime": "kiro", "name": "Kiro CLI", "launcher": "kiro", "instance": "external-1", "caps": caps})
	waitWithin(t, time.Second, "built-in Kiro companion yielded", func() bool {
		got := starts(marks)
		return len(got) == 2 && got[1] == "stopped"
	})
	waitWithin(t, time.Second, "yielded built-in Kiro connection closed", func() bool {
		select {
		case <-builtin.peer.Done():
			return true
		default:
			return false
		}
	})
	if active, ok := n.runtimeHost.reg.activeInstance(kiroRuntimeID); !ok || active != "external-1" {
		t.Fatalf("active Kiro instance %q, want the external one", active)
	}
	before := probes.Load()
	waitFor(t, "probed while the external companion is connected", func() bool { return probes.Load() >= before+2 })
	if got := starts(marks); len(got) != 2 {
		t.Fatalf("built-in restarted while the external companion was connected: %v", got)
	}

	_ = external.conn.Close()
	waitFor(t, "built-in Kiro companion resumed", func() bool { return len(starts(marks)) == 3 })
	n.runtimeHost.setKiroBridge(false)
	if got := starts(marks); len(got) != 4 || got[3] != "stopped" {
		t.Fatalf("resumed Kiro companion was not stopped cleanly: %v", got)
	}
}

// The node writes out the embedded package and hands the companion its endpoint, kiro-cli, its instance and
// --parent-stdin: nothing has to be passed by hand, on Windows included.
func TestKiroBridgeCommandExtractsAndPassesFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs", kiroPackage)
	for rel, body := range map[string]string{
		"kiro/package.json":        `{"type":"module"}`,
		"kiro/companion.mjs":       "console.log('ok')\n",
		"kiro/lib/runtime.js":      "export {}\n",
		"runtime-sdk/package.json": `{"type":"module"}`,
		"runtime-sdk/index.js":     "export {}\n",
	} {
		p := filepath.Join(pkgRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeNode := filepath.Join(dir, "node-22")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.19.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, filepath.Join(dir, "pkgs"))
	t.Setenv("PERSONA_NODEJS", fakeNode)
	program := filepath.Join(dir, "home", ".persona", "bin", "persona-node")
	oldSelf := selfProgram
	selfProgram = func(string, string) (string, string, error) { return program, program, nil }
	t.Cleanup(func() { selfProgram = oldSelf })

	sock := filepath.Join(dir, "state", "runtime.sock")
	rh := testRuntimeHost(t, "test", sock)
	cmd, err := kiroBridgeCommand(context.Background(), rh, "/usr/local/bin/kiro-cli", "builtin-kiro-1-1")
	if err != nil {
		t.Fatalf("kiroBridgeCommand: %v", err)
	}
	wantPrefix := filepath.Join(dir, "state", "runtime-packages", kiroPackage) + string(filepath.Separator)
	if !strings.HasPrefix(cmd.Dir, wantPrefix) {
		t.Fatalf("cmd.Dir = %q, want prefix %q", cmd.Dir, wantPrefix)
	}
	if cmd.Args[1] != filepath.Join(cmd.Dir, "kiro", "companion.mjs") {
		t.Fatalf("cmd.Args[1] = %q", cmd.Args[1])
	}
	if _, err := os.Stat(cmd.Args[1]); err != nil {
		t.Fatalf("unpacked companion.mjs missing: %v", err)
	}
	for _, flag := range []string{"--socket", rh.dialPath(), "--kiro-bin", "/usr/local/bin/kiro-cli", "--parent-stdin", "--instance", "builtin-kiro-1-1"} {
		if !slices.Contains(cmd.Args, flag) {
			t.Fatalf("cmd.Args %v missing %q", cmd.Args, flag)
		}
	}
	if i := slices.Index(cmd.Args, "--personad-bin"); i < 0 || i+1 >= len(cmd.Args) || cmd.Args[i+1] != program {
		t.Fatalf("cmd.Args %v: want --personad-bin %s", cmd.Args, program)
	}
	if !slices.Contains(cmd.Env, "PERSONA_RUNTIME_SOCKET="+rh.dialPath()) {
		t.Fatal("PERSONA_RUNTIME_SOCKET not set for the companion")
	}
}

// Another runtime never counts as an external Kiro companion.
func TestKiroPeersIgnoreOtherRuntimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		client, hello := startOpencodeHello(t, ctx, host, "opencode", "x")
		defer client.Close()
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		if host.kiroConnected() {
			t.Fatal("an opencode runtime counted as a Kiro companion")
		}
	})
}
