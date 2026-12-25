package codexdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RestartInterval bounds how often one home's daemon may be restarted by healing.
const RestartInterval = time.Minute

// SocketGoneCode is the refusal code for a live daemon whose control socket vanished.
const SocketGoneCode = "codex_daemon_socket_gone"

// SocketGoneMessage is the fixed, actionable refusal for a vanished control socket.
const SocketGoneMessage = "这台电脑上 Codex 的共享 app-server 还在运行，但它的控制 socket（/tmp/codex-daemon-*）已经不在了（多半是 /tmp 被清理过），新开的 Codex 都连不上它。" +
	"在这台电脑上运行 `codex app-server daemon restart` 后再试（会断开挂在它上面的 Codex 会话，会话记录还在，可以恢复）。"

// StableDir returns the first absolute existing directory among dirs, or "". The
// daemon inherits a working directory that survives worktree cleanup.
func StableDir(dirs []string, exists func(string) bool) string {
	for _, dir := range dirs {
		if filepath.IsAbs(dir) && exists(dir) {
			return dir
		}
	}
	return ""
}

// RestartEnv builds the daemon restart environment from the process environment:
// every CODEX_HOME entry is dropped and the chosen home appended last.
func RestartEnv(environ []string, home string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "CODEX_HOME=") {
			out = append(out, entry)
		}
	}
	return append(out, "CODEX_HOME="+home)
}

// RestartDaemon runs `codex app-server daemon restart` from the stable daemon
// directory with the restart CODEX_HOME environment. It bounds process teardown
// with a short WaitDelay so a stuck daemon cannot outlive the caller context.
func RestartDaemon(ctx context.Context, cli, dir, home string) error {
	cmd := exec.CommandContext(ctx, cli, "app-server", "daemon", "restart")
	cmd.Dir = dir
	cmd.Env = RestartEnv(os.Environ(), home)
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// pidRecord is one daemon.pid / app-server.pid JSON row.
type pidRecord struct {
	PID int32 `json:"pid"`
}

// HasLiveDaemonPID reports whether a daemon PID file names a live process of
// this user. Codex writes daemon.pid for a daemon-owned install and
// app-server.pid for standalone installs; the check only informs the hint, since
// Codex verifies process identity for lifecycle operations.
func HasLiveDaemonPID(home string) bool {
	state := filepath.Join(home, "app-server-daemon")
	for _, name := range []string{"daemon.pid", "app-server.pid"} {
		b, err := os.ReadFile(filepath.Join(state, name))
		if err != nil {
			continue
		}
		var record pidRecord
		if json.Unmarshal(b, &record) == nil && osproc.AliveMine(int(record.PID)) {
			return true
		}
	}
	return false
}

// ResolveSocket maps a control alias to the real daemon socket target. When
// nil, SocketGone uses SocketPath directly.
type ResolveSocket func(path string) (string, error)

// SocketGone reports a missing control socket target while a daemon PID file
// names a live process of this user. The returned coded error names the fix.
// Without a daemon, a dangling alias or an unrelated socket it returns nil.
func SocketGone(home string, resolve ResolveSocket) error {
	if home == "" {
		return nil
	}
	if resolve == nil {
		resolve = SocketPath
	}
	alias := filepath.Join(home, "app-server-control", "app-server-control.sock")
	st, err := os.Lstat(alias)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		return nil // no alias: no 0.163 daemon here, or a plain socket whose absence codex reports itself
	}
	if _, err := resolve(alias); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !HasLiveDaemonPID(home) {
		return nil // no daemon running: codex starts one and makes the socket again
	}
	return &rpc.Error{Code: SocketGoneCode, Message: SocketGoneMessage, Data: json.RawMessage(`{"delivered":"none"}`)}
}

// HealPorts are the node-owned boundaries HealSocket needs for canonicalizing
// the home, checking active turns, reserving the per-home restart rate limit,
// running the restart command and dropping stale connections once recovered.
// The underlying struct stays unexported behind this alias so the library adds
// no app-exported-record count.
type HealPorts = healPorts

type healPorts struct {
	CanonicalHome func(home string) string
	ResolveSocket ResolveSocket
	HasActiveTurn func(home string) bool
	// ReserveRestart atomically checks the per-home rate-limit window and
	// records this attempt when allowed, returning false when throttled.
	ReserveRestart func(home string, interval time.Duration) bool
	Restart        func(ctx context.Context, home string) error
	RestartTimeout time.Duration
	Logf           func(format string, args ...any)
	OnHealed       func(home string)
}

// HealSocket heals a dangling Codex daemon control socket when the home is
// idle and its per-home rate-limit window allows a restart. Any uncertainty
// keeps the original SocketGone refusal; even failed restart attempts stay
// reserved so periodic discovery cannot loop.
func HealSocket(ctx context.Context, home string, p HealPorts) error {
	if p.CanonicalHome != nil {
		home = p.CanonicalHome(home)
	}
	gone := SocketGone(home, p.ResolveSocket)
	if gone == nil {
		return nil
	}
	if p.ReserveRestart == nil || ctx.Err() != nil || (p.HasActiveTurn != nil && p.HasActiveTurn(home)) {
		return gone
	}
	if !p.ReserveRestart(home, RestartInterval) {
		return gone
	}
	// Recheck after reserving: a hook or daemon notification may have arrived during the first scan.
	if (p.HasActiveTurn != nil && p.HasActiveTurn(home)) || ctx.Err() != nil {
		return gone
	}
	timeout := p.RestartTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if p.Restart == nil {
		return gone
	}
	if err := p.Restart(rctx, home); err != nil {
		if p.Logf != nil {
			p.Logf("codex daemon restart: %v", err)
		}
		return gone
	}
	if SocketGone(home, p.ResolveSocket) != nil {
		return gone
	}
	if p.OnHealed != nil {
		p.OnHealed(home)
	}
	return nil
}
