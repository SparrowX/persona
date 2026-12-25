package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Claude Desktop catalog parser, session folding/linking and project
// placement live in the execution-domain package node/agentexec/claude/desktop.
// This file keeps the node-owned directory/platform seams, the physical-dir
// placement bridge and the W9-A2b flow adapters.
type claudeDesktopIndex = desktop.ClaudeDesktopIndex

// desktopFolds is the node-side fold input cached with the offline scan.
type desktopFolds struct {
	earlier map[string][]desktop.ClaudeDesktopNow
	before  map[string][]string
}

// claudeDesktopDirs and claudeDesktopOpens stay node-owned so the white-box
// tests can redirect the index directories and model either platform; the
// default implementations live in the desktop package.
var claudeDesktopDirs = desktop.DefaultDirs
var claudeDesktopOpens = desktop.OpensOnThisPlatform()

func readClaudeDesktopIndex(home string) claudeDesktopIndex {
	return desktop.ReadIndexDirs(claudeDesktopDirs(home))
}

func placeClaudeDesktop(list []proto.Session, origins map[string]string, home string) {
	desktop.PlaceClaudeDesktopWithResolver(list, origins, home, func(dir string) string {
		return gitops.PhysicalDirs.Lookup(dir).Root()
	})
}

// --- W9-A2b dependency-inversion adapters -----------------------------------
// Thin bridges from the desktop sink ports to *Node and the test-overridable
// package vars; the vars are read at call time so white-box redirects keep working.

type desktopExecPort struct{}

func (desktopExecPort) DesktopCLI() (string, error) { return desktopClaudeCLI() }
func (desktopExecPort) CLIsIn(goos string, dirs []string) []string {
	return claudeDesktopCLIsIn(goos, dirs)
}
func (desktopExecPort) Program(path string) (string, []string, error) {
	return desktopClaudeProgram(path)
}
func (desktopExecPort) Dirs(home string) []string { return claudeDesktopDirs(home) }

type desktopBaseDeps struct {
	desktopExecPort
	n *Node
}

func (d *desktopBaseDeps) Home() string                { return d.n.home }
func (d *desktopBaseDeps) Scoped() bool                { return d.n.sessionScope != nil }
func (d *desktopBaseDeps) OpensEnabled() bool          { return claudeDesktopOpens }
func (d *desktopBaseDeps) Clock() desktop.DesktopClock { return desktop.DesktopRealClock{} }
func (d *desktopBaseDeps) StateAvailable() bool        { return d.n.state != nil }
func (d *desktopBaseDeps) StateLoaded(ctx context.Context) error {
	return d.n.state.loaded(ctx)
}
func (d *desktopBaseDeps) Index() desktop.ClaudeDesktopIndex {
	return readClaudeDesktopIndex(d.n.home)
}
func (d *desktopBaseDeps) StateGet(id string) (desktop.DesktopNewState, bool) {
	if d.n.state == nil {
		return desktop.DesktopNewState{}, false
	}
	st, ok := d.n.state.get(id)
	if !ok {
		return desktop.DesktopNewState{}, false
	}
	return desktop.NewDesktopNewState(st.Launcher, st.Cwd, st.StartedAt, st.DesktopImportPlan, st.PlanThen), true
}

func (n *Node) desktopStartDeps() *desktopStartDeps { return &desktopStartDeps{desktopBaseDeps{n: n}} }
func (n *Node) desktopOpenDeps() *desktopOpenDeps   { return &desktopOpenDeps{desktopBaseDeps{n: n}} }
func (n *Node) desktopModelsDeps() *desktopModelsDeps {
	return &desktopModelsDeps{desktopBaseDeps{n: n}}
}
func (n *Node) desktopNewFlow() *desktop.DesktopNewFlow {
	return desktop.NewDesktopNewFlow(n.desktopStartDeps())
}
func (n *Node) desktopOpenFlow() *desktop.DesktopOpenFlow {
	return desktop.NewDesktopOpenFlow(n.desktopOpenDeps())
}
func (n *Node) desktopModelsFlow() *desktop.DesktopModelsFlow {
	return desktop.NewDesktopModelsFlow(n.desktopModelsDeps())
}
