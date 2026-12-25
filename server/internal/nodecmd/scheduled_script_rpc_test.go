//go:build !windows

package nodecmd

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNodeScheduledScriptRPCEnforcesAuthenticatedMachineAndCapability(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.ScheduledScript) {
		t.Fatalf("nodeproto.Announced missing %q", nodeproto.ScheduledScript)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Keep HOME short so Unix sockets stay within sun_path limits, and pin PATH
	// to minimal POSIX bins so node.info does not probe slow external CLIs.
	home, err := os.MkdirTemp("", "ss-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("PERSONA_HUB_TOKEN", "must-not-leak")

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- n.Serve(ctx, local, local, nil) }()
	client := rpc.New("h", remote)
	go client.Serve(ctx, remote)

	req := proto.ScheduledScript{
		MachineID:      wireids.MachineID("box-1"),
		Interpreter:    "/bin/sh",
		Source:         `printf '{"version":1,"payload":{"arg":"%s","tok":"%s"}}' "$1" "$PERSONA_HUB_TOKEN"; printf 'warn' >&2`,
		Args:           []string{"v1"},
		Directory:      dir,
		TimeoutSeconds: 5,
		Output:         proto.ScriptJSON,
	}

	// Before node.configure assigns the authenticated machine ID, scheduled.script must refuse.
	var res proto.ScheduledScriptResult
	if err := client.Call(ctx, proto.MethodScheduledScript, req, &res); err == nil {
		t.Fatal("accepted scheduled.script before node.configure assigned machine_id")
	}

	// Configure the node's authenticated machine identity.
	if err := client.Call(ctx, nodeproto.MethodConfigure, map[string]any{"machine_id": "box-1"}, nil); err != nil {
		t.Fatalf("node.configure: %v", err)
	}

	// Verify node.info announces scheduled_script_v1.
	var info proto.NodeInfo
	if err := client.Call(ctx, "node.info", struct{}{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	if !slices.Contains(info.Capabilities, nodeproto.ScheduledScript) {
		t.Fatalf("node.info capabilities missing %q: %v", nodeproto.ScheduledScript, info.Capabilities)
	}

	// Mismatched machine target must be refused.
	wrong := req
	wrong.MachineID = wireids.MachineID("box-other")
	if err := client.Call(ctx, proto.MethodScheduledScript, wrong, &res); err == nil {
		t.Fatal("accepted scheduled.script targeting another machine")
	}

	// Matching machine target succeeds with separated stderr and stripped hub credentials.
	if err := client.Call(ctx, proto.MethodScheduledScript, req, &res); err != nil {
		t.Fatalf("scheduled.script RPC: %v", err)
	}
	if !res.Completed || res.ExitCode == nil || *res.ExitCode != 0 || !res.HadDiagnostics || res.Overflow {
		t.Fatalf("unexpected script RPC result: %+v", res)
	}
	if string(res.Stdout) != `{"version":1,"payload":{"arg":"v1","tok":""}}` {
		t.Fatalf("unexpected stdout: %q", string(res.Stdout))
	}

	cancel()
	_ = remote.Close()
	_ = local.Close()
	<-serveDone
}
