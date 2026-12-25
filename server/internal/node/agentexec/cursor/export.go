package cursor

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
)

type (
	ACPBridge   = cursorACPBridge
	Chat        = cursorChat
	Snapshot    = cursorSnapshot
	PaneReport  = cursorPaneReport
	Launch      = cursorLaunch
	ItemsParams = cursorItemsParams
)

var (
	ACPPermissionModes = cursorACPPermissionModes
	ACPBridgeRestart   = cursorACPBridgeRestart
)

const (
	ACPRuntimeID           = cursorACPRuntimeID
	ApprovalPrefix         = cursorApprovalPrefix
	CodeACPAuthRequired    = codeCursorACPAuthRequired
	CodeACPHandshakeFailed = codeCursorACPHandshakeFailed
	CodeACPUnavailable     = codeCursorACPUnavailable
	IDPrefix               = cursorIDPrefix
	Label                  = cursorLabel
	LaunchSlack            = cursorLaunchSlack
)

func HooksState(path string, want map[string]json.RawMessage) (string, error) {
	return cursorHooksState(path, want)
}
func EditHooks(path string, want map[string]json.RawMessage) (bool, error) {
	return editCursorHooks(path, want)
}
func HooksWanted(bin, dir, home string) map[string]json.RawMessage {
	return cursorHooksWanted(bin, dir, home)
}

func Root(home string) string              { return cursorRoot(home) }
func WorkspaceDir(root, cwd string) string { return cursorWorkspaceDir(root, cwd) }
func FindAgentExecutable() string          { return findCursorAgentExecutable() }

func NewACPBridge(home string, conn io.ReadWriteCloser, logf func(string, ...any)) *ACPBridge {
	return newCursorACPBridge(home, conn, logf)
}

func ItemsOf(s *Snapshot, raw json.RawMessage) agentjson.Object { return cursorItemsOf(s, raw) }
func Row(ch Chat) proto.Session                                 { return cursorRow(ch) }

func (s *Snapshot) Items() []proto.Item { return s.items }
func (s *Snapshot) ToSeq() int          { return s.toSeq }
func (s *Snapshot) History() string     { return s.history }

func (b *ACPBridge) SetDefaultMode(m string) { b.setDefaultMode(m) }
func (b *ACPBridge) InstanceID() string      { return b.instance }
func (b *ACPBridge) RunContext(ctx context.Context, version string) error {
	return b.run(ctx, version)
}

func NewLaunch(cwd string, at time.Time) Launch {
	return cursorLaunch{cwd: cwd, at: at}
}

func (r PaneReport) Conversation() string { return r.conversation }
func (r PaneReport) Path() string         { return r.path }
