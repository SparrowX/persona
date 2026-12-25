package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Paseo engine (docs/integrations/paseo.md). Pure JS runtime selection, package store, bridge argument building,
// exit diagnostics, and supervision state live in server/internal/node/agentexec/light; this file keeps the
// RuntimeHost lifecycle wiring, Node.paseoEngine projection, and compatibility shims used by AGY and node helpers.

// paseoPackage is the bridge's package (runtimepkg.Packages).
const paseoPackage = "persona-paseo-runtime"

// paseoRuntimeID is the runtime id the bridge says hello with (the engine's sessions' space kind).
const paseoRuntimeID = proto.EnginePaseo

// jsRuntime is kept in package node for agybridge.go; env delegates to agentexec/light.
type jsRuntime struct {
	Path     string
	Electron bool   // ELECTRON_RUN_AS_NODE=1
	Version  string // the Node.js version it reported
	From     string // where it was found, for the log
}

func (js jsRuntime) env(base []string) []string {
	return light.JSRuntimeEnv(base, js.Electron)
}

func commonNodePaths() []string {
	return light.CommonNodePaths(agentSystemDirs, distroNodeDir, light.Home(), fnmNodePaths)
}

// processExecutable is the executable a process of this user runs, as the kernel says ("" when it cannot be told):
// /proc/<pid>/exe on Linux, KERN_PROCARGS2's executable path on macOS (processExecPath). Never the process's name,
// which it may change: Paseo's supervisor calls itself "Paseo Supervisor". Tests replace it.
var processExecutable = func(pid int) string {
	p, err := processExecPath(pid)
	if err != nil || !filepath.IsAbs(p) {
		return ""
	}
	return p
}

// writePackageWithReservation delegates to agentexec/light for agybridge.go and agydesktopbridge.go.
func writePackageWithReservation(dir string, pkg *runtimepkg.Package, reserve bool) (string, error) {
	return light.WritePackageWithReservation(dir, pkg, reserve)
}

// paseoBridge runs the bridge for a runtime host while the engine wants it.
type paseoBridge struct {
	// lifecycleMu serializes start/stop transitions across unlocked waits (<-done); always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc // ends the running loop; nil while it does not run
	done        chan struct{}
	mon         light.PaseoMonitor
}

// setPaseoBridge runs the bridge (on) or stops it (off) for this runtime host. Called whenever a hub connection says
// which engine the machine uses.
func (rh *RuntimeHost) setPaseoBridge(on bool) {
	if !on {
		rh.stopPaseoBridge("the engine is not Paseo any more")
		return
	}
	b := rh.paseo()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	b.cancel, b.done = cancel, done
	b.mon.Reset()
	go func() {
		defer close(done)
		b.mon.Loop(ctx, rh.runPaseoBridge, rh.logger.Printf)
	}()
}

func (rh *RuntimeHost) stopPaseoBridge(reason string) {
	b := rh.paseo()
	rh.stopEngineBridge("paseo", &b.lifecycleMu, &b.mu, &b.cancel, &b.done, reason)
}

// paseoBridgeNote is node.info's note on a Paseo that answers while its bridge is not connected, "" while the bridge
// is not wanted or still has time to connect.
func (rh *RuntimeHost) paseoBridgeNote() string {
	b := rh.paseo()
	b.mu.Lock()
	active := b.cancel != nil
	b.mu.Unlock()
	return b.mon.Note(active)
}

// paseoBridgeCommand is how the bridge is run (tests replace it with a fake that need not be JavaScript).
var paseoBridgeCommand = func(ctx context.Context, rh *RuntimeHost) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(paseoPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Paseo bridge (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackage(filepath.Join(filepath.Dir(rh.path), "runtime-packages", paseoPackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write the bridge: %w", err)
	}
	home := light.PaseoHome()
	js, err := light.FindPaseoJSRuntime(ctx, home, agentSystemDirs, distroNodeDir, light.Home(), fnmNodePaths, processExecutable)
	if err != nil {
		return nil, err
	}
	rh.logger.Printf("paseo bridge: Node.js %s, %s: %s", js.Version(), js.From(), js.Path())
	cmd := exec.Command(js.Path(), light.PaseoBridgeArgs(dir, rh.dialPath(), rh.mcpConfig(), home)...)
	cmd.Env = withOpGuardEnv(js.Env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+rh.dialPath())), filepath.Dir(rh.path))
	cmd.Dir = dir
	return cmd, nil
}

// runPaseoBridge runs the bridge once, until it exits or ctx ends.
func (rh *RuntimeHost) runPaseoBridge(ctx context.Context) error {
	cmd, err := paseoBridgeCommand(ctx, rh)
	if err != nil {
		return err
	}
	return rh.paseo().mon.RunChild(ctx, cmd, rh.logger.Printf)
}

// paseoEngine is the Paseo engine as found on this machine for node.info: available when the bridge is connected or
// the Paseo daemon answers; its version is Paseo's (what the bridge said in its hello).
func (n *Node) paseoEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EnginePaseo, Name: proto.EngineNames[proto.EnginePaseo]}
	var h *runtimeConn
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		h = n.runtimes.byRuntime(paseoRuntimeID)
		n.runtimes.mu.Unlock()
	}
	if h != nil {
		h.mu.Lock()
		e.Version = h.hello.Version
		h.mu.Unlock()
		e.Available = true
		e.Note = light.PaseoVersionNote(e.Version)
		return e
	}
	e.Available = light.Reachable(ctx, light.PaseoHome())
	if n.runtimeHost != nil && e.Available {
		e.Note = n.runtimeHost.paseoBridgeNote()
	}
	return e
}

// Compatibility wrappers kept for untouched node and AGY files; implementations live in agentexec/light.

func userHome() string { return light.Home() }

func dirExists(p string) bool { return light.DirExists(p) }

func logLines(r io.Reader, f func(string)) { light.LogLines(r, f) }

func isNodeBinary(p string) bool { return light.IsNodeBinary(p) }
