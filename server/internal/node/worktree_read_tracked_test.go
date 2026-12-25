//go:build !node_shard || node_extgate

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorktreeReadTrackedRPCAndSecretGuard(t *testing.T) {
	f := newPullFixture(t)
	ctx := t.Context()

	writeFile := func(rel string, data []byte) {
		t.Helper()
		full := filepath.Join(f.local, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("docs/plan.md", []byte("# Plan\nStep 1\n"))
	writeFile("id_rsa", []byte("PRIVATE KEY"))
	runPullGit(t, f.local, "add", "docs/plan.md", "id_rsa")
	runPullGit(t, f.local, "commit", "-m", "fixture files")

	call := func(params proto.WorktreeReadTrackedParams) (proto.WorktreeReadTrackedResult, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, err := f.node.handle(ctx, proto.MethodWorktreeReadTracked, raw)
		if err != nil {
			return proto.WorktreeReadTrackedResult{}, err
		}
		res, ok := out.(proto.WorktreeReadTrackedResult)
		if !ok {
			t.Fatalf("unexpected response type %T", out)
		}
		return res, nil
	}

	res, err := call(proto.WorktreeReadTrackedParams{Cwd: f.local, Paths: []string{"docs/plan.md"}})
	if err != nil {
		t.Fatalf("read tracked failed: %v", err)
	}
	wantSum := sha256.Sum256([]byte("# Plan\nStep 1\n"))
	if res.Root != realPath(f.local) || res.Origin == "" || len(res.Files) != 1 ||
		res.Files[0].SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, err := call(proto.WorktreeReadTrackedParams{Cwd: f.local, Paths: []string{"id_rsa"}}); err == nil {
		t.Fatal("expected node secret guard refusal for id_rsa")
	}
}
