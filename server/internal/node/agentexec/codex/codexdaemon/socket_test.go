package codexdaemon_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/rpc"
)

func daemonSocketHome(t *testing.T, root string) string {
	t.Helper()
	ctl := filepath.Join(root, ".codex", "app-server-control")
	if err := os.MkdirAll(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	parent, _ := filepath.EvalSymlinks(ctl)
	tmp, _ := filepath.EvalSymlinks("/tmp")
	sum := sha256.Sum256([]byte(filepath.Join(parent, "app-server-control.sock")))
	target := filepath.Join(tmp, "codex-daemon-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:]))
	if err := os.Symlink(target, filepath.Join(ctl, "app-server-control.sock")); err != nil {
		t.Fatal(err)
	}
	daemon := filepath.Join(root, ".codex", "app-server-daemon")
	if err := os.MkdirAll(daemon, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, ".codex")
}

func writeDaemonFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func rpcErrorCode(err error) string {
	var coded *rpc.Error
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ""
}

// Migrated from node/codex_daemon_socket_test.go (Refs #41307, W13-5F).
func TestSocketGoneLiveAndStoppedDaemon(t *testing.T) {
	root := t.TempDir()
	codex := filepath.Join(root, ".codex")
	if err := codexdaemon.SocketGone(codex, nil); err != nil {
		t.Fatalf("no daemon: %v", err)
	}
	daemonSocketHome(t, root)
	writeDaemonFile(t, filepath.Join(codex, "app-server-daemon", "daemon.pid"),
		fmt.Sprintf(`{"pid":%d,"processStartTime":"x"}`, os.Getpid()))
	err := codexdaemon.SocketGone(codex, nil)
	if err == nil || rpcErrorCode(err) != codexdaemon.SocketGoneCode || !strings.Contains(err.Error(), "codex app-server daemon restart") {
		t.Fatalf("running daemon without its socket: %v", err)
	}
	writeDaemonFile(t, filepath.Join(codex, "app-server-daemon", "daemon.pid"), `{"pid":2147483600}`)
	if err := codexdaemon.SocketGone(codex, nil); err != nil {
		t.Fatalf("stopped daemon: %v", err)
	}
}

// Migrated verbatim from node/codex_daemon_socket_test.go (Refs #41307, W13-5F).
func TestCodexDaemonSocketGoneStandalone(t *testing.T) {
	for _, tc := range []struct {
		name, primary, standalone string
		wantHint                  bool
	}{
		{name: "standalone only", standalone: fmt.Sprintf(`{"pid":%d,"processStartTime":"x"}`, os.Getpid()), wantHint: true},
		{name: "invalid primary", primary: "{", standalone: fmt.Sprintf(`{"pid":%d}`, os.Getpid()), wantHint: true},
		{name: "dead standalone", standalone: `{"pid":2147483600}`},
		{name: "invalid standalone", standalone: `{"pid":4294967296}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			codex := daemonSocketHome(t, root)
			state := filepath.Join(codex, "app-server-daemon")
			if tc.primary != "" {
				writeDaemonFile(t, filepath.Join(state, "daemon.pid"), tc.primary)
			}
			writeDaemonFile(t, filepath.Join(state, "app-server.pid"), tc.standalone)
			if err := codexdaemon.SocketGone(codex, nil); (err != nil) != tc.wantHint || (err != nil && rpcErrorCode(err) != codexdaemon.SocketGoneCode) {
				t.Fatalf("restart hint = %v, want hint %t", err, tc.wantHint)
			}
		})
	}
}

// Migrated from node/codex_daemon_socket_test.go (Refs #41307, W13-5F).
func TestHealSocketRateLimitAliasAndCancellation(t *testing.T) {
	root := t.TempDir()
	codex := daemonSocketHome(t, root)
	realHome, err := filepath.EvalSymlinks(codex)
	if err != nil {
		t.Fatal(err)
	}
	writeDaemonFile(t, filepath.Join(realHome, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))

	var mu sync.Mutex
	restarts := map[string]time.Time{}
	now := time.Unix(1700000000, 0)
	calls := 0
	healed := 0
	ports := codexdaemon.HealPorts{
		CanonicalHome: func(h string) string {
			if r, err := filepath.EvalSymlinks(h); err == nil {
				return r
			}
			return h
		},
		HasActiveTurn: func(string) bool { return false },
		ReserveRestart: func(h string, interval time.Duration) bool {
			mu.Lock()
			defer mu.Unlock()
			if last, ok := restarts[h]; ok && now.Sub(last) < interval {
				return false
			}
			restarts[h] = now
			return true
		},
		Restart: func(ctx context.Context, got string) error {
			calls++
			if got != realHome {
				t.Errorf("restart home = %q, want %q", got, realHome)
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 10*time.Second {
				t.Error("unbounded restart")
			}
			return errors.New("fixture restart failed")
		},
		OnHealed: func(string) { healed++ },
	}

	for range 3 {
		if err := codexdaemon.HealSocket(context.Background(), realHome, ports); rpcErrorCode(err) != codexdaemon.SocketGoneCode {
			t.Fatal(err)
		}
	}
	if calls != 1 || healed != 0 {
		t.Fatalf("restart loop: %d attempts, healed=%d", calls, healed)
	}
	alias := filepath.Join(t.TempDir(), "codex-home")
	if err := os.Symlink(realHome, alias); err != nil {
		t.Fatal(err)
	}
	if err := codexdaemon.HealSocket(context.Background(), alias, ports); rpcErrorCode(err) != codexdaemon.SocketGoneCode || calls != 1 {
		t.Fatalf("home alias bypassed rate limit: %v calls=%d", err, calls)
	}

	// Advancing past RestartInterval allows a retry; a canceled context still skips restart.
	now = now.Add(codexdaemon.RestartInterval + time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := codexdaemon.HealSocket(ctx, realHome, ports); rpcErrorCode(err) != codexdaemon.SocketGoneCode || calls != 1 {
		t.Fatalf("canceled restart: %v calls=%d", err, calls)
	}

	// A successful restart that clears daemon.pid heals the socket and invokes OnHealed.
	ports.Restart = func(_ context.Context, got string) error {
		calls++
		return os.Remove(filepath.Join(got, "app-server-daemon", "daemon.pid"))
	}
	if err := codexdaemon.HealSocket(context.Background(), realHome, ports); err != nil {
		t.Fatalf("healed restart failed: %v", err)
	}
	if calls != 2 || healed != 1 {
		t.Fatalf("calls=%d healed=%d, want 2 and 1", calls, healed)
	}
}

// Migrated from node/codex_daemon_socket_test.go (Refs #41307, W13-5F).
func TestHealSocketConcurrentAttemptsAndHomeIsolation(t *testing.T) {
	root := t.TempDir()
	home := daemonSocketHome(t, root)
	writeDaemonFile(t, filepath.Join(home, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))

	var mu sync.Mutex
	restarts := map[string]time.Time{}
	var calls atomic.Int32
	ports := codexdaemon.HealPorts{
		HasActiveTurn: func(string) bool { return false },
		ReserveRestart: func(h string, interval time.Duration) bool {
			mu.Lock()
			defer mu.Unlock()
			if time.Since(restarts[h]) < interval {
				return false
			}
			restarts[h] = time.Now()
			return true
		},
		Restart: func(context.Context, string) error {
			calls.Add(1)
			return errors.New("fixture unavailable")
		},
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := codexdaemon.HealSocket(context.Background(), home, ports); rpcErrorCode(err) != codexdaemon.SocketGoneCode {
				t.Errorf("refusal: %v", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent restart attempts = %d", calls.Load())
	}

	other := daemonSocketHome(t, t.TempDir())
	writeDaemonFile(t, filepath.Join(other, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))
	if err := codexdaemon.HealSocket(context.Background(), other, ports); rpcErrorCode(err) != codexdaemon.SocketGoneCode || calls.Load() != 2 {
		t.Fatalf("another home's rate limit: %v attempts=%d", err, calls.Load())
	}
}
