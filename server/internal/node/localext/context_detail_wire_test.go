package localext

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var updateContextDetailWire = flag.Bool("update-context-detail-wire", false, "rewrite testdata/context_detail_wire/*.json from the current reply")

// The Context Inspector reads the session.context_detail reply as the node's
// RPC encoder writes it. These files pin those bytes: < > & are not escaped,
// Chinese stays UTF-8, an empty list is [] and an empty optional field is left
// out. A change to how the reply is built must leave every file as it is.
func TestContextDetailWireBytes(t *testing.T) {
	for name, collect := range map[string]func(*testing.T) (any, error){
		"empty":            collectEmptyContextDetail,
		"claude-assistant": collectClaudeAssistantContextDetail,
		"codex-workspace":  collectCodexWorkspaceContextDetail,
	} {
		t.Run(name, func(t *testing.T) {
			detail, err := collect(t)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := rpc.Marshal(detail)
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw, '\n')
			path := filepath.Join("testdata", "context_detail_wire", name+".json")
			if *updateContextDetailWire {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, want) {
				t.Fatalf("session.context_detail bytes changed for %s\n got: %s\nwant: %s", name, raw, want)
			}
		})
	}
}

// An agent the inspector does not read gives the three lists, empty.
func collectEmptyContextDetail(t *testing.T) (any, error) {
	return NewContextSources(t.TempDir(), "", "", nil, nil).Collect(t.Context(), &proto.Session{SessionID: "pi-wire", Agent: "pi"})
}

// A main-chat Claude session: rules, skills, the memory index, runtime
// injections, configured and listed MCP servers and the mounted Persona tools.
func collectClaudeAssistantContextDetail(t *testing.T) (any, error) {
	home := t.TempDir()
	profile := filepath.Join(home, ".claude")
	cwd := filepath.Join(home, "work")
	memory := filepath.Join(home, ".persona", "memory")
	transcriptFile := filepath.Join(home, "transcripts", "claude-wire.jsonl")
	contextFixture(t, profile, "CLAUDE.md", "全局规则：先读 <README> & 再动手\n")
	contextFixture(t, cwd, "CLAUDE.md", "Workspace rule: keep a < b && c > d\n")
	contextFixture(t, profile, "skills/plan/SKILL.md", "---\nname: plan\ndescription: 计划 <steps> & notes\n---\n正文 <body> & more\n")
	contextFixture(t, cwd, ".claude/skills/docs/SKILL.md", "---\nname: docs\ndescription: Docs & guides\n---\nRead <docs> first\n")
	contextFixture(t, memory, MemoryIndexName, "索引 <index> & links\n")
	contextFixture(t, profile, ".claude.json", `{"mcpServers":{"notes":{"tools":["read","write"]}}}`)
	contextFixture(t, cwd, ".mcp.json", `{"mcpServers":{"local":{"tools":["run"]}}}`)
	snapshot := "<persona-context>\n快照：分支 <main> & 改动\n</persona-context>"
	handoff := `<persona-context kind="engine-switch" title="切换引擎 <A&B>" from="agy" to="claude" model="opus">` + "\n交接 <notes> & 摘要\n</persona-context>"
	line := `{"type":"user","message":{"role":"user","content":` + mustJSONString(t, snapshot+"\n"+handoff+"\n问题 <q> & a") + `}}`
	contextFixture(t, filepath.Dir(transcriptFile), filepath.Base(transcriptFile), line+"\n")
	discover := func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
		return assistantwire.MCPToolsReply{Folding: true, Tools: []proto.Tool{{Name: "kb_search"}, {Name: "todo_list", DeferLoading: true}}}, nil
	}
	src := NewContextSources(home, profile, transcriptFile, []string{"mcp__docs__find", "mcp__docs__open"}, []string{"mcp__docs__open"}).
		InAssistant(filepath.Join(home, ".persona", "assistant"), memory, false, "claude-wire-canonical", discover)
	return src.Collect(t.Context(), &proto.Session{SessionID: "claude-wire", Agent: "claude", Assistant: true, Cwd: cwd})
}

// A Codex workspace session: no memory index, a skill without front matter,
// a configured-only server, and more runtime injections than the reply keeps.
func collectCodexWorkspaceContextDetail(t *testing.T) (any, error) {
	home := t.TempDir()
	profile := filepath.Join(home, ".codex")
	cwd := filepath.Join(home, "repo")
	contextFixture(t, profile, "AGENTS.md", "Codex rules & <tags>\n")
	contextFixture(t, cwd, "AGENTS.md", "仓库规则\n")
	contextFixture(t, cwd, ".agents/skills/plain/SKILL.md", "no front matter")
	contextFixture(t, profile, "config.toml", "[mcp_servers.notes]\nenabled_tools = [\"write\",\"read\"]\ndisabled_tools = [\"write\"]\n[mcp_servers.off]\nenabled=false\n")
	var blocks strings.Builder
	for i := range maxRuntimeInjections + 1 {
		fmt.Fprintf(&blocks, "<persona-context kind=\"context\" title=\"块 %d\">\n第 %d 段 <x> & y\n</persona-context>\n", i, i)
	}
	rollout := filepath.Join(home, ".codex", "sessions", "rollout-wire.jsonl")
	line := `{"type":"event_msg","payload":{"type":"user_message","message":` + mustJSONString(t, blocks.String()+"Question") + `}}`
	contextFixture(t, filepath.Dir(rollout), filepath.Base(rollout), line+"\n")
	return NewContextSources(home, profile, rollout, nil, nil).Collect(t.Context(), &proto.Session{SessionID: "codex-wire", Agent: "codex", Cwd: cwd})
}
