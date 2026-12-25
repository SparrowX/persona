//go:build !node_shard || node_launcher

package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
)

// TestLauncherKeyHelperUsesRootKillGroupOnCancel keeps the root-side wiring check for
// killGroupOnCancel passed into orchestrator.RunKeyHelper. Pure key-helper precedence and
// failure/leak contracts live in agentexec/usagequota and agentexec/usagequota/orchestrator.
func TestLauncherKeyHelperUsesRootKillGroupOnCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the mock helper is a POSIX shell script")
	}
	helper := filepath.Join(t.TempDir(), "key-helper.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s-key\\n' \"$MOCK_KEY_PREFIX\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"MOCK_KEY_PREFIX": "sk-node"}
	key, err := orchestrator.RunKeyHelper(context.Background(), helper, env, t.TempDir(), 5*time.Second, killGroupOnCancel)
	if err != nil || key != "sk-node-key" {
		t.Fatalf("RunKeyHelper with root killGroupOnCancel = %q, %v; want sk-node-key", key, err)
	}
}
