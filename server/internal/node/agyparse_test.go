//go:build !node_shard || node_agy

package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func agyParseLine(index int, typ, status, created, content string) string {
	return fmt.Sprintf(`{"step_index":%d,"type":%q,"status":%q,"created_at":%q,"content":%q}`+"\n", index, typ, status, created, content)
}

// agyReadNow is what agyRead makes of conversation agyTestID's transcript under data root dir as it is now.
func agyReadNow(t *testing.T, n *Node, dir string) agyHistory {
	t.Helper()
	root, err := agyBrain(dir, agyTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h, _, err := n.agyRead(root, filepath.Join(dir, agyTestID), agyTestID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Pure incremental export parsing and fold-isolation white-box tests live in
// server/internal/node/agentexec/agy/parse_incremental_test.go. Keep the Node
// RPC integration test here.

// An item or image a pane does not have is not_found (404), not an uncoded error the hub serves as 502 (#13470).
func TestAgyPaneMissingItemIsNotFound(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID), agentOf(cursorAgent, "", proto.StatusIdle, "w1:p2", "w1:t1", "w1", home, "cursor"))
	agyTestFile(t, n.agyDataRoot(), agyTestID, agyParseLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "Hello"))
	for _, c := range []struct{ method, session string }{
		{"session.item", agyTestRow},
		{"session.image", agyTestRow},
		{"session.item", "cursor-w1-p2"},
		{"session.image", "cursor-w1-p2"},
	} {
		raw, _ := json.Marshal(map[string]any{"session_id": c.session, "item_id": "missing#0"})
		_, err := n.handle(t.Context(), c.method, raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeNotFound {
			t.Fatalf("%s of %s: %v, want %s", c.method, c.session, err, proto.CodeNotFound)
		}
	}
}
