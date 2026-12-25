package gates_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEvaluateHubToolBoundaryConstraints(t *testing.T) {
	// Inactive constraints allow all tools.
	if denied, reason := gates.EvaluateHubTool(nil, "mail_send", json.RawMessage(`{}`), true, true, false); denied {
		t.Fatalf("nil constraints denied mail_send: %s", reason)
	}

	// no_outward_send blocks external sends and non-readonly connector tools while allowing supervision/reads.
	outward := &proto.BoundaryConstraints{NoOutwardSend: true}
	for _, tc := range []struct {
		name        string
		isConnector bool
		known       bool
		readOnly    bool
		wantDenied  bool
	}{
		{"mail_send", true, true, false, true},
		{"mcp__persona__mail_send", true, true, false, true},
		{"imessage_send", true, true, false, true},
		{"lark_send_message", true, true, false, true},
		{"channel_reply", false, false, false, true},
		{"larkx_reply", false, false, false, true},
		{"a2a_send", false, false, false, true},
		{"phone_notify", false, false, false, true},
		{"outbound_doc_prepare", false, false, false, true},
		{"mail_list", true, true, true, false},
		{"lark_search", true, true, true, false},
		{"report_to_supervisor", false, false, false, false},
		{"todo_decisions", false, false, false, false},
		{"todo_decision_add", false, false, false, false},
		{"kb_get", false, false, false, false},
	} {
		denied, reason := gates.EvaluateHubTool(outward, tc.name, json.RawMessage(`{}`), tc.isConnector, tc.known, tc.readOnly)
		if denied != tc.wantDenied {
			t.Errorf("no_outward_send tool %q: denied=%v (%s), want %v", tc.name, denied, reason, tc.wantDenied)
		}
	}

	// no_file_writes blocks hub file/knowledge write tools.
	noWrites := &proto.BoundaryConstraints{NoFileWrites: true}
	for _, tool := range []string{"file_transfer", "browser_fetch_download", "kb_write"} {
		if denied, _ := gates.EvaluateHubTool(noWrites, tool, json.RawMessage(`{}`), false, false, false); !denied {
			t.Errorf("no_file_writes should deny %q", tool)
		}
	}
	if denied, reason := gates.EvaluateHubTool(noWrites, "report_to_supervisor", json.RawMessage(`{}`), false, false, false); denied {
		t.Errorf("no_file_writes should allow report_to_supervisor: %s", reason)
	}

	// no_git_push_merge blocks PR merge / git push MCP tools.
	noGit := &proto.BoundaryConstraints{NoGitPushMerge: true}
	if denied, _ := gates.EvaluateHubTool(noGit, "github_pr_merge", json.RawMessage(`{}`), true, true, false); !denied {
		t.Error("no_git_push_merge should deny github_pr_merge")
	}

	// denied_tools blocks explicitly listed tools including namespaced MCP variants.
	deniedTools := &proto.BoundaryConstraints{DeniedTools: []string{"task_spawn", "kb_get"}}
	for _, tool := range []string{"task_spawn", "mcp__persona__kb_get", "KB_GET"} {
		if denied, _ := gates.EvaluateHubTool(deniedTools, tool, json.RawMessage(`{}`), false, false, false); !denied {
			t.Errorf("denied_tools should deny %q", tool)
		}
	}

	// Malformed persisted constraints fail closed.
	corrupt := &proto.BoundaryConstraints{NoFileWrites: true, WritableRoots: []string{"/work/repo"}}
	if denied, _ := gates.EvaluateHubTool(corrupt, "kb_get", json.RawMessage(`{}`), false, false, false); !denied {
		t.Error("malformed constraints must fail closed")
	}
}

func TestValidatePlanBoundaryInheritsParentConstraints(t *testing.T) {
	parent := &proto.BoundaryConstraints{
		NoOutwardSend: true,
		WritableRoots: []string{"/work/repo"},
	}
	child := &proto.BoundaryConstraints{
		NoGitPushMerge: true,
		WritableRoots:  []string{"/work/repo/sub"},
	}
	got, err := gates.ValidatePlanBoundary(child, parent)
	if err != nil {
		t.Fatalf("ValidatePlanBoundary: %v", err)
	}
	if !got.NoOutwardSend || !got.NoGitPushMerge || len(got.WritableRoots) != 1 || got.WritableRoots[0] != "/work/repo/sub" {
		t.Fatalf("unexpected effective boundary: %+v", got)
	}
}

func TestEvaluateHubToolWritableRoots(t *testing.T) {
	bc := &proto.BoundaryConstraints{
		WritableRoots: []string{"/work/repo/docs"},
	}

	// file_transfer fetch outside writable_roots, prefix trap, traversal, empty dest, relative dest, or send must be denied.
	deniedTransfers := []struct {
		name string
		args string
	}{
		{"outside dest", `{"direction":"fetch","machine":"other","path":"/remote/a.txt","dest":"/etc/passwd"}`},
		{"prefix trap", `{"direction":"fetch","machine":"other","path":"/remote/a.txt","dest":"/work/repo/docs-other/a.txt"}`},
		{"dotdot traversal", `{"direction":"fetch","machine":"other","path":"/remote/a.txt","dest":"/work/repo/docs/../secret.txt"}`},
		{"nested dotdot inside root", `{"direction":"fetch","machine":"other","path":"/remote/a.txt","dest":"/work/repo/docs/sub/../../secret.txt"}`},
		{"empty dest defaults outside root", `{"direction":"fetch","machine":"other","path":"/remote/a.txt"}`},
		{"relative dest", `{"direction":"fetch","machine":"other","path":"/remote/a.txt","dest":"docs/a.txt"}`},
		{"tilde dest without known home", `{"direction":"fetch","machine":"other","path":"/remote/a.txt","dest":"~/docs/a.txt"}`},
		{"remote send writes outside local roots", `{"direction":"send","machine":"other","path":"/work/repo/docs/a.txt","dest":"/tmp/out.txt"}`},
		{"malformed json fails closed", `{not-json`},
		{"unknown direction fails closed", `{"direction":"mirror","machine":"other","path":"/remote/a.txt","dest":"/work/repo/docs/a.txt"}`},
	}
	for _, tc := range deniedTransfers {
		denied, reason := gates.EvaluateHubTool(bc, "file_transfer", json.RawMessage(tc.args), false, false, false)
		if !denied {
			t.Errorf("file_transfer (%s) unexpectedly allowed under writable_roots", tc.name)
		}
		if denied && reason == "" {
			t.Errorf("file_transfer (%s) denied with empty reason", tc.name)
		}
	}

	// file_transfer fetch inside writable_roots and read-only list are allowed.
	for _, args := range []string{
		`{"direction":"fetch","machine":"other","path":"/remote/report.md","dest":"/work/repo/docs/report.md"}`,
		`{"direction":"fetch","machine":"other","path":"/remote/report.md","dest":"/work/repo/docs"}`,
		`{"direction":"list"}`,
	} {
		if denied, reason := gates.EvaluateHubTool(bc, "file_transfer", json.RawMessage(args), false, false, false); denied {
			t.Errorf("file_transfer (%s) unexpectedly denied: %s", args, reason)
		}
	}

	// Tilde dest expands against caller home when known.
	homeBC := &proto.BoundaryConstraints{WritableRoots: []string{"/home/alice/repo/docs"}}
	if denied, reason := gates.EvaluateHubToolWithHome(homeBC, "/home/alice", "file_transfer", json.RawMessage(`{"direction":"fetch","machine":"other","path":"/remote/a.md","dest":"~/repo/docs/a.md"}`), false, false, false); denied {
		t.Errorf("home-expanded in-root file_transfer denied: %s", reason)
	}
	if denied, _ := gates.EvaluateHubToolWithHome(homeBC, "/home/alice", "file_transfer", json.RawMessage(`{"direction":"fetch","machine":"other","path":"/remote/a.md","dest":"~/other/a.md"}`), false, false, false); !denied {
		t.Error("home-expanded out-of-root file_transfer must be denied")
	}

	// Other hub write tools without a provable destination inside writable_roots fail closed.
	for _, tool := range []string{"browser_fetch_download", "kb_write", "kb_create", "kb_edit", "kb_delete", "note_write", "artifact_write"} {
		if denied, _ := gates.EvaluateHubTool(bc, tool, json.RawMessage(`{"filename":"out.bin"}`), false, false, false); !denied {
			t.Errorf("hub write tool %q must be denied under writable_roots when target cannot be proven inside roots", tool)
		}
	}

	// Read-only hub tools remain allowed under writable_roots.
	for _, tool := range []string{"report_to_supervisor", "todo_decisions", "kb_get"} {
		if denied, reason := gates.EvaluateHubTool(bc, tool, json.RawMessage(`{}`), false, false, false); denied {
			t.Errorf("read/supervision tool %q unexpectedly denied under writable_roots: %s", tool, reason)
		}
	}
}

func TestEvaluateHubToolRelativeWritableRoots(t *testing.T) {
	relDocs := &proto.BoundaryConstraints{WritableRoots: []string{"docs"}}
	relDot := &proto.BoundaryConstraints{WritableRoots: []string{"."}}

	// Relative writable_roots resolve against an absolute session cwd.
	for _, tc := range []struct {
		name       string
		bc         *proto.BoundaryConstraints
		home       string
		sessionCwd string
		dest       string
		wantDenied bool
	}{
		{"posix inside relative docs", relDocs, "/home/alice", "/home/alice/repo", "/home/alice/repo/docs/out.md", false},
		{"posix exact relative docs", relDocs, "/home/alice", "/home/alice/repo", "/home/alice/repo/docs", false},
		{"posix tilde dest inside relative docs", relDocs, "/home/alice", "/home/alice/repo", "~/repo/docs/out.md", false},
		{"posix prefix trap denied", relDocs, "/home/alice", "/home/alice/repo", "/home/alice/repo/docs-other/out.md", true},
		{"posix outside dir denied", relDocs, "/home/alice", "/home/alice/repo", "/home/alice/repo/src/main.go", true},
		{"posix traversal denied", relDocs, "/home/alice", "/home/alice/repo", "/home/alice/repo/docs/../src/main.go", true},
		{"posix dot root allows inside cwd", relDot, "/home/alice", "/home/alice/repo", "/home/alice/repo/README.md", false},
		{"posix dot root denies sibling", relDot, "/home/alice", "/home/alice/repo", "/home/alice/other/README.md", true},
		{"missing session cwd fails closed", relDocs, "/home/alice", "", "/home/alice/repo/docs/out.md", true},
		{"relative session cwd fails closed", relDocs, "/home/alice", "repo", "/home/alice/repo/docs/out.md", true},
		{"traversal in session cwd fails closed", relDocs, "/home/alice", "/home/alice/../outside", "/home/outside/docs/out.md", true},
		{"windows inside relative docs", relDocs, `C:\Users\alice`, `C:\Users\alice\repo`, `C:\Users\alice\repo\docs\out.md`, false},
		{"windows outside relative docs", relDocs, `C:\Users\alice`, `C:\Users\alice\repo`, `C:\Users\alice\repo\src\out.md`, true},
	} {
		args, _ := json.Marshal(map[string]any{
			"direction": "fetch", "machine": "other", "path": "/remote/a.md", "dest": tc.dest,
		})
		denied, reason := gates.EvaluateHubToolWithContext(tc.bc, tc.home, tc.sessionCwd, "file_transfer", args, false, false, false)
		if denied != tc.wantDenied {
			t.Errorf("%s: denied=%v (%s), want %v", tc.name, denied, reason, tc.wantDenied)
		}
	}
}
