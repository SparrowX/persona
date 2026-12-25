package gates_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestHubBoundaryEvaluationMonotonicProperty(t *testing.T) {
	tools := []struct {
		name        string
		isConnector bool
		known       bool
		readOnly    bool
	}{
		{"mail_send", true, true, false},
		{"mail_list", true, true, true},
		{"a2a_send", false, false, false},
		{"phone_notify", false, false, false},
		{"file_transfer", false, false, false},
		{"github_pr_merge", true, true, false},
		{"report_to_supervisor", false, false, false},
		{"todo_decisions", false, false, false},
		{"kb_get", false, false, false},
	}

	rapid.Check(t, func(t *rapid.T) {
		genBC := func(prefix string) *proto.BoundaryConstraints {
			bc := &proto.BoundaryConstraints{
				NoFileWrites:   rapid.Bool().Draw(t, prefix+"_nw"),
				NoGitPushMerge: rapid.Bool().Draw(t, prefix+"_ng"),
				NoOutwardSend:  rapid.Bool().Draw(t, prefix+"_no"),
			}
			if rapid.Bool().Draw(t, prefix+"_dt") {
				bc.DeniedTools = []string{rapid.SampledFrom([]string{"kb_get", "task_spawn", "mail_list"}).Draw(t, prefix+"_tool")}
			}
			norm, err := bc.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			return norm
		}

		parent := genBC("parent")
		child := genBC("child")
		effective, err := gates.ValidatePlanBoundary(child, parent)
		if err != nil {
			t.Fatalf("ValidatePlanBoundary: %v", err)
		}

		tc := rapid.SampledFrom(tools).Draw(t, "tool")
		deniedParent, _ := gates.EvaluateHubTool(parent, tc.name, json.RawMessage(`{}`), tc.isConnector, tc.known, tc.readOnly)
		deniedChild, _ := gates.EvaluateHubTool(child, tc.name, json.RawMessage(`{}`), tc.isConnector, tc.known, tc.readOnly)
		deniedEff, _ := gates.EvaluateHubTool(effective, tc.name, json.RawMessage(`{}`), tc.isConnector, tc.known, tc.readOnly)

		if (deniedParent || deniedChild) && !deniedEff {
			t.Fatalf("effective boundary weakened hub denial for %q: parent=%+v child=%+v eff=%+v", tc.name, parent, child, effective)
		}
		// Inactive constraints never deny.
		if deniedNil, _ := gates.EvaluateHubTool(nil, tc.name, json.RawMessage(`{}`), tc.isConnector, tc.known, tc.readOnly); deniedNil {
			t.Fatalf("nil constraints unexpectedly denied %q", tc.name)
		}
	})
}

func TestHubBoundaryDeniedToolsNamespaceProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-z]{3,8}_[a-z]{3,8}`).Draw(t, "tool")
		bc := &proto.BoundaryConstraints{DeniedTools: []string{name}}
		for _, cand := range []string{name, strings.ToUpper(name), "mcp__persona__" + name} {
			if denied, _ := gates.EvaluateHubTool(bc, cand, json.RawMessage(`{}`), false, false, false); !denied {
				t.Fatalf("EvaluateHubTool did not deny %q when %q is in denied_tools", cand, name)
			}
		}
		// Supervision reporting remains allowed unless explicitly listed in denied_tools.
		if name != "report_to_supervisor" {
			if denied, reason := gates.EvaluateHubTool(bc, "report_to_supervisor", json.RawMessage(`{}`), false, false, false); denied {
				t.Fatalf("report_to_supervisor unexpectedly denied: %s", reason)
			}
		}
	})
}

func TestHubBoundaryWritableRootsProperty(t *testing.T) {
	bc := &proto.BoundaryConstraints{WritableRoots: []string{"/work/repo/docs"}}
	rapid.Check(t, func(t *rapid.T) {
		seg := rapid.StringMatching(`[a-z][a-z0-9_-]{0,10}`).Draw(t, "seg")
		file := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}\.md`).Draw(t, "file")

		// Clean in-root fetch destination is allowed.
		inArgs, _ := json.Marshal(map[string]any{
			"direction": "fetch", "machine": "other", "path": "/remote/" + file,
			"dest": "/work/repo/docs/" + seg + "/" + file,
		})
		if denied, reason := gates.EvaluateHubTool(bc, "file_transfer", inArgs, false, false, false); denied {
			t.Fatalf("in-root file_transfer denied: %s", reason)
		}

		// Out-of-root, sibling prefix collision, traversal, and remote send are ALWAYS denied.
		escapes := []map[string]any{
			{"direction": "fetch", "machine": "other", "path": "/remote/" + file, "dest": "/work/repo/docs-" + seg + "/" + file},
			{"direction": "fetch", "machine": "other", "path": "/remote/" + file, "dest": "/work/repo/docs/../" + seg + "/" + file},
			{"direction": "fetch", "machine": "other", "path": "/remote/" + file, "dest": "/tmp/" + seg + "/" + file},
			{"direction": "fetch", "machine": "other", "path": "/remote/" + file},
			{"direction": "send", "machine": "other", "path": "/work/repo/docs/" + file, "dest": "/work/repo/docs/" + file},
		}
		for _, payload := range escapes {
			raw, _ := json.Marshal(payload)
			if denied, _ := gates.EvaluateHubTool(bc, "file_transfer", raw, false, false, false); !denied {
				t.Fatalf("escaping file_transfer payload %s was allowed", raw)
			}
		}

		// Relative writable_roots resolve against an absolute session cwd and fail closed when cwd is missing/relative.
		relBC := &proto.BoundaryConstraints{WritableRoots: []string{seg}}
		cwd := "/work/" + seg + "_repo"
		relIn, _ := json.Marshal(map[string]any{
			"direction": "fetch", "machine": "other", "path": "/remote/" + file,
			"dest": cwd + "/" + seg + "/" + file,
		})
		if denied, reason := gates.EvaluateHubToolWithContext(relBC, "/home/alice", cwd, "file_transfer", relIn, false, false, false); denied {
			t.Fatalf("in-root relative file_transfer denied: %s", reason)
		}
		for _, badCwd := range []string{"", "relative/cwd"} {
			if denied, _ := gates.EvaluateHubToolWithContext(relBC, "/home/alice", badCwd, "file_transfer", relIn, false, false, false); !denied {
				t.Fatalf("relative root with invalid session cwd %q must fail closed", badCwd)
			}
		}
		relPrefixTrap, _ := json.Marshal(map[string]any{
			"direction": "fetch", "machine": "other", "path": "/remote/" + file,
			"dest": cwd + "/" + seg + "-other/" + file,
		})
		if denied, _ := gates.EvaluateHubToolWithContext(relBC, "/home/alice", cwd, "file_transfer", relPrefixTrap, false, false, false); !denied {
			t.Fatalf("relative root prefix trap %s was allowed", relPrefixTrap)
		}
	})
}
