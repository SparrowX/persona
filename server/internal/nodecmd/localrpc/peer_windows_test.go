//go:build windows

package localrpc

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
)

const (
	peerHelperModeEnv   = "PERSONA_LOCALRPC_PEER_HELPER_MODE"
	peerHelperTargetEnv = "PERSONA_LOCALRPC_PEER_HELPER_TARGET"
)

func TestPeerPIDHelperProcess(t *testing.T) {
	mode := os.Getenv(peerHelperModeEnv)
	target := os.Getenv(peerHelperTargetEnv)
	if mode == "" || target == "" {
		return
	}
	var (
		c   net.Conn
		err error
	)
	switch mode {
	case "unix":
		c, err = net.DialTimeout("unix", target, 5*time.Second)
	case "pipe":
		timeout := 5 * time.Second
		c, err = winio.DialPipe(target, &timeout)
	default:
		os.Exit(2)
	}
	if err != nil {
		t.Fatalf("dial %s %s: %v", mode, target, err)
	}
	defer c.Close()
	// Hold connection open until the server closes it so PeerPID/SameUser inspect a live process.
	buf := make([]byte, 1)
	_, _ = c.Read(buf)
	os.Exit(0)
}

func startPeerHelper(t *testing.T, mode, target string) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPeerPIDHelperProcess$")
	cmd.Env = append(os.Environ(),
		peerHelperModeEnv+"="+mode,
		peerHelperTargetEnv+"="+target,
	)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper (%s): %v", mode, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd, cmd.Process.Pid
}

func TestPeerPIDWindowsUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "peer.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	_, wantPID := startPeerHelper(t, "unix", sock)

	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept unix: %v", err)
	}
	defer conn.Close()

	gotPID, err := PeerPID(conn)
	if err != nil {
		t.Fatalf("PeerPID(unix): %v", err)
	}
	if gotPID != wantPID {
		t.Fatalf("PeerPID(unix) = %d, want %d", gotPID, wantPID)
	}
	if !SameUser(conn) {
		t.Fatalf("SameUser(unix) = false, want true for same-user child process")
	}
}

func TestPeerPIDWindowsNamedPipe(t *testing.T) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	pipe := `\\.\pipe\persona-test-peer-` + hex.EncodeToString(b[:])
	ln, err := winio.ListenPipe(pipe, nil)
	if err != nil {
		t.Fatalf("listen pipe: %v", err)
	}
	defer ln.Close()

	_, wantPID := startPeerHelper(t, "pipe", pipe)

	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept pipe: %v", err)
	}
	defer conn.Close()

	gotPID, err := PeerPID(conn)
	if err != nil {
		t.Fatalf("PeerPID(pipe): %v", err)
	}
	if gotPID != wantPID {
		t.Fatalf("PeerPID(pipe) = %d, want %d", gotPID, wantPID)
	}
	if !SameUser(conn) {
		t.Fatalf("SameUser(pipe) = false, want true for same-user child process")
	}
}

func TestPeerPIDWindowsRejectsTCPConn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	if pid, err := PeerPID(server); err == nil || pid != 0 {
		t.Fatalf("PeerPID(tcp) = (%d, %v), want error", pid, err)
	}
	if SameUser(server) {
		t.Fatal("SameUser(tcp) = true, want false")
	}
}
