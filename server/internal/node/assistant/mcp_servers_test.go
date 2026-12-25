package assistant

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func writeFakeMCPBin(t *testing.T, dir, name, helpOut string) string {
	t.Helper()
	return fakeexe.Write(t, filepath.Join(dir, name), "#!/bin/sh\necho "+osproc.ShellQuote(helpOut)+"\n") // <name>.exe on Windows (#32726)
}

func exampleMCPServer() proto.AssistantMCPServer {
	return proto.AssistantMCPServer{
		Plugin: "example", ID: "example", Command: "example-agent", Env: "PERSONA_EXAMPLE_AGENT",
		Args: []string{"mcp-server", "--control"}, Requires: []string{"mcp-server", "--control"},
		Allow: []string{"hub_agents", "agent_sessions"}, Deny: []string{"approval_decide", "herdr_prompt"},
	}
}

func TestAssistantMCPServersNone(t *testing.T) {
	servers, allow, deny := MCPServers(nil)
	if len(servers) != 0 || allow != nil || deny != nil {
		t.Fatalf("got %v / %v / %v", servers, allow, deny)
	}
}

func TestAssistantMCPServersRules(t *testing.T) {
	bin := writeFakeMCPBin(t, t.TempDir(), "example-agent", "Usage: example-agent mcp-server --control")
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)
	servers, allow, deny := MCPServers([]proto.AssistantMCPServer{exampleMCPServer()})
	m, _ := servers["example"].(map[string]any)
	args, _ := m["args"].([]string)
	if m["command"] != bin || strings.Join(args, " ") != "mcp-server --control" {
		t.Fatalf("got %v", m)
	}
	if _, ok := m["env"]; ok {
		t.Fatal("no env: the command reads its own config, Persona passes no tokens")
	}
	if !slices.Equal(allow, []string{"mcp__example__hub_agents", "mcp__example__agent_sessions"}) {
		t.Fatalf("allow %v", allow)
	}
	if !slices.Equal(deny, []string{"mcp__example__approval_decide", "mcp__example__herdr_prompt"}) {
		t.Fatalf("deny %v", deny)
	}
	// The assistant's own server name is never taken.
	s := exampleMCPServer()
	s.ID = "persona"
	if servers, _, _ := MCPServers([]proto.AssistantMCPServer{s}); len(servers) != 0 {
		t.Fatalf("took persona: %v", servers)
	}
}

func TestAssistantMCPBin(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeMCPBin(t, dir, "example-agent", "Usage: example-agent mcp-server --control")
	oldBin := writeFakeMCPBin(t, t.TempDir(), "example-agent", "Usage: example-agent mcp-server")
	s := exampleMCPServer()

	// PERSONA_ overrides executable lookup without reading unrelated variables.
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)
	t.Setenv("OTHER_EXAMPLE_AGENT", filepath.Join(dir, "missing"))
	if got := mcpBin(s); got != bin {
		t.Fatalf("env override: got %q, want %q", got, bin)
	}

	// An explicit empty value turns the server off even when PATH has the command.
	t.Setenv("PERSONA_EXAMPLE_AGENT", "")
	t.Setenv("PATH", dir)
	if got := mcpBin(s); got != "" {
		t.Fatalf("explicit empty should turn off, got %q", got)
	}
	t.Setenv("PERSONA_EXAMPLE_AGENT", "off")
	if got := mcpBin(s); got != "" {
		t.Fatalf("off should turn off, got %q", got)
	}

	// With the override absent, an unrelated variable cannot enable the server.
	os.Unsetenv("PERSONA_EXAMPLE_AGENT")
	t.Setenv("OTHER_EXAMPLE_AGENT", bin)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if got := mcpBin(s); got != "" {
		t.Fatalf("unrelated variable enabled server: %q", got)
	}

	// A build whose --help lacks a word of requires is left out.
	t.Setenv("PERSONA_EXAMPLE_AGENT", oldBin)
	if got := mcpBin(s); got != "" {
		t.Fatalf("older build should be left out, got %q", got)
	}
	t.Setenv("PERSONA_EXAMPLE_AGENT", filepath.Join(dir, "missing"))
	if got := mcpBin(s); got != "" {
		t.Fatalf("missing override: got %q", got)
	}

	// Neither set: PATH, then ~/bin.
	os.Unsetenv("PERSONA_EXAMPLE_AGENT")
	t.Setenv("PATH", dir)
	if got := mcpBin(s); got != bin {
		t.Fatalf("PATH: got %q, want %q", got, bin)
	}
	t.Setenv("PATH", filepath.Dir(oldBin))
	t.Setenv("HOME", t.TempDir())
	if got := mcpBin(s); got != "" {
		t.Fatalf("older build on PATH: got %q", got)
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	inHome := writeFakeMCPBin(t, filepath.Join(home, "bin"), "example-agent", "mcp-server --control")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)
	if got := mcpBin(s); got != inHome {
		t.Fatalf("~/bin: got %q, want %q", got, inHome)
	}
	t.Setenv("HOME", t.TempDir())
	if got := mcpBin(s); got != "" {
		t.Fatalf("absent: got %q", got)
	}

	// Without requires any executable will do; a command name with a slash is never looked up.
	s.Requires = nil
	t.Setenv("PATH", filepath.Dir(oldBin))
	if got := mcpBin(s); got != oldBin {
		t.Fatalf("no requires: got %q", got)
	}
	s.Command = "../example-agent"
	if got := mcpBin(s); got != "" {
		t.Fatalf("a path as command: got %q", got)
	}
}
