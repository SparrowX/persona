//go:build linux && (!node_shard || node_agy)

package node

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pure Linux /proc/locks presence probe and batch sweep tests live in
// server/internal/node/agentexec/agy/panebind/presence_linux_test.go. Keep the
// real-flock herdrNode RPC integration test here.
func TestAgyCompanionRowRefusedLinuxRealFlock(t *testing.T) {
	if _, err := os.ReadFile(panebind.DefaultProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}

	n, _, _ := herdrNode(t)
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", dir)
	acpRow := "agy-" + agyTestID
	release := agyPresenceLockFile(t, dir, agyTestID)

	for _, method := range []string{"session.send", proto.MethodSessionSendUnseen, "session.interrupt", "session.rewind"} {
		_, err := request(t, n, method, map[string]any{"session_id": acpRow, "text": "x", "client_msg_id": "c1"})
		if refusalCode(err) != codeAgyInTerminal {
			t.Errorf("%s while a terminal holds the real flock: %v", method, err)
		}
	}
	if _, _, held := n.agyOpenCall("session.items", acpRow); held {
		t.Error("a read was refused")
	}
	release()
	if _, _, held := n.agyOpenCall("session.send", acpRow); held {
		t.Error("refused after the terminal's agy released the flock")
	}
}
