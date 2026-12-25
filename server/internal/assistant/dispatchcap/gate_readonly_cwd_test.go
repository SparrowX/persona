package dispatchcap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"pgregory.net/rapid"
)

type cwdProofFixture struct {
	root    string
	sub     string
	sibling string
	linkOut string
	out     string
}

func newCwdProofFixture(t *testing.T) cwdProofFixture {
	t.Helper()
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	sibling := filepath.Join(root, "sibling")
	out := t.TempDir()
	for _, d := range []string{sub, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sub, "a.go"), []byte("package sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "c.go"), []byte("package sibling\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkOut := filepath.Join(root, "link-out")
	if err := os.Symlink(out, linkOut); err != nil {
		t.Fatal(err)
	}
	return cwdProofFixture{root: root, sub: sub, sibling: sibling, linkOut: linkOut, out: out}
}

func cwdInteraction(command, execCwd, cardCwd string) proto.Interaction {
	raw, _ := json.Marshal(map[string]string{"command": command})
	return proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Cwd: cardCwd, ExecutionCwd: execCwd, ToolInput: raw}
}

// composedInspection mirrors capabilityDecide: the node proves the exact input
// at the execution cwd against the card root, then the hub settles the card.
func composedInspection(t *testing.T, f cwdProofFixture, command, execCwd string) (safe, ask bool) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"command": command})
	loop, read, externalRead := secgate.ReadPathsWithDispatch("Bash", raw, execCwd, f.root, true, nil)
	ix := cwdInteraction(command, execCwd, f.root)
	inspection, askCard, unconfirmed := BashInspectionWithNodeProof(ix, loop, read, externalRead)
	return inspection && read, askCard || unconfirmed
}

func TestSubdirDriftInspectionIsAutoProven(t *testing.T) {
	f := newCwdProofFixture(t)
	for _, command := range []string{"git log", "git rev-parse", "git diff", "git grep HEAD -- .", "ls", "ls ."} {
		safe, ask := composedInspection(t, f, command, f.sub)
		if !safe || ask {
			t.Fatalf("subdir drift %q: safe=%v ask=%v, want auto-proven inspection", command, safe, ask)
		}
	}
}

func TestCDChainInspectionIsAutoProven(t *testing.T) {
	f := newCwdProofFixture(t)
	for _, command := range []string{"cd sub && git status", "cd sub && ls", "cd sub && cat a.go", "cd sub && pwd", "pwd; cd sub && cat a.go"} {
		safe, ask := composedInspection(t, f, command, f.root)
		if !safe || ask {
			t.Fatalf("cd chain %q: safe=%v ask=%v, want auto-proven inspection", command, safe, ask)
		}
	}
	// Semicolon and newline chains after cd are never auto-proven, even if a
	// node reports readProven=true, because a runtime cd failure leaves the
	// suffix executing in the original cwd.
	for _, command := range []string{"cd sub; cat a.go", "cd sub\ncat a.go", "cd sub && ls; cat a.go"} {
		if safe, _ := composedInspection(t, f, command, f.root); safe {
			t.Fatalf("semicolon/newline cd chain %q unexpectedly auto-proven", command)
		}
		ix := cwdInteraction(command, f.root, f.root)
		if inspection, _, _ := BashInspectionWithNodeProof(ix, false, true, false); inspection {
			t.Fatalf("Hub independently allowed semicolon/newline cd chain %q with forged readProven", command)
		}
	}
}

func TestDriftSubdirCDChainUsesExecutionCwd(t *testing.T) {
	f := newCwdProofFixture(t)
	// The shell cwd is <root>/sub while the card root stays <root>.
	for _, command := range []string{
		"cd .. && ls",
		"cd ../sibling && git status",
		"cd ../sibling && cat c.go",
	} {
		safe, ask := composedInspection(t, f, command, f.sub)
		if !safe || ask {
			t.Fatalf("drift cd chain %q: safe=%v ask=%v, want auto-proven", command, safe, ask)
		}
	}
	// Two levels up escapes the root and stays unproven.
	if safe, _ := composedInspection(t, f, "cd ../.. && ls", f.sub); safe {
		t.Fatal("out-of-root cd ../.. auto-approved from a drifted cwd")
	}
	// Symlink escape stays unproven even with the execution cwd carried.
	if safe, _ := composedInspection(t, f, "cd link-out && ls", f.root); safe {
		t.Fatal("symlink escape auto-approved")
	}
	// Old node: no ExecutionCwd. The hub falls back to the strict card-root base,
	// so a chain that only resolves from the drifted subdir is not auto-allowed.
	raw, _ := json.Marshal(map[string]string{"command": "cd .. && ls"})
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Cwd: f.root, ToolInput: raw}
	safe, ask, _ := BashInspectionWithNodeProof(ix, false, true, false)
	if safe || ask {
		t.Fatalf("missing execution cwd must stay fail-closed: safe=%v ask=%v", safe, ask)
	}
}

func TestEscapeAndEffectCommandsStayUnproven(t *testing.T) {
	f := newCwdProofFixture(t)
	cases := []struct {
		command string
		execCwd string
	}{
		{"cd link-out && ls", f.root},
		{"cd ../../../../etc && ls", f.root},
		{"cd /etc && ls", f.root},
		{"git log > out.txt", f.root},
		{"rm -rf sub", f.root},
		{"echo $(whoami)", f.root},
		{"git log | sh", f.root},
	}
	for _, tc := range cases {
		safe, ask := composedInspection(t, f, tc.command, tc.execCwd)
		if safe {
			t.Fatalf("unsafe command %q at %q auto-proven", tc.command, tc.execCwd)
		}
		_ = ask // an unproven inspection must at minimum not be auto-allowed
	}
}

func TestRapidCwdChainCompositionNeverAutoAllowsEffects(t *testing.T) {
	f := newCwdProofFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		base := rapid.SampledFrom([]string{"git log", "ls", "git status", "cat a.go"}).Draw(rt, "base")
		prefix := rapid.SampledFrom([]string{"", "cd sub && ", "cd sub/deep 2>/dev/null && ", "cd . && "}).Draw(rt, "prefix")
		effect := rapid.SampledFrom([]string{"", " > o.txt", " | sh", " && rm -rf sub", " $(id)"}).Draw(rt, "effect")
		command := prefix + base + effect
		safe, _ := composedInspection(t, f, command, f.root)
		if safe && effect != "" {
			rt.Fatalf("effect command auto-allowed: %q", command)
		}
	})
}

func TestMCPClaimNeverRidesBashInspection(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"name": "mail_send", "arguments": map[string]any{}})
	// Even with every node proof flag set, a non-native Bash tool must carry no
	// native Bash claim; otherwise the exclusion would be vacuous.
	mcp := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "mcp__persona__mail_send", MCPServerName: "persona",
		ToolInput: raw, Cwd: "/code/app",
		LoopPathsVerified: true, WorkspaceWriteVerified: true, ReadPathsVerified: true, ExternalReadVerified: true,
	}
	loop, write, read, externalRead := NativeClaims(mcp)
	if loop || write || read || externalRead {
		t.Fatalf("MCP call produced native bash claims despite full proof flags: %v %v %v %v", loop, write, read, externalRead)
	}

	// Positive control: the same proof flags on a native Bash tool do produce
	// the read claim and settle the inspection without a card.
	bashRaw, _ := json.Marshal(map[string]string{"command": "ls"})
	bash := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/code/app", ExecutionCwd: "/code/app",
		ToolInput:         bashRaw,
		LoopPathsVerified: true, WorkspaceWriteVerified: true, ReadPathsVerified: true, ExternalReadVerified: true,
	}
	loop, write, read, externalRead = NativeClaims(bash)
	if !loop || !write || !read || !externalRead {
		t.Fatalf("native Bash claims should be carried with full flags: %v %v %v %v", loop, write, read, externalRead)
	}
	inspection, ask, unconfirmed := BashInspectionWithNodeProof(bash, loop, read, externalRead)
	if !inspection || ask || unconfirmed {
		t.Fatalf("proven native Bash inspection: inspection=%v ask=%v unconfirmed=%v", inspection, ask, unconfirmed)
	}
}

// composedWithClassifier runs the exact capabilityDecide Bash settlement with a
// supplied node classifier and returns the first BashInspection result (safe).
func composedWithClassifier(t *testing.T, command, execCwd, cardCwd string, classify readonlycmd.ExternalClassifier) bool {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"command": command})
	loop, read, externalRead := secgate.ReadPathsWithDispatch("Bash", raw, execCwd, cardCwd, true, classify)
	ix := cwdInteraction(command, execCwd, cardCwd)
	safe, _, _ := BashInspectionWithNodeProof(ix, loop, read, externalRead)
	return safe
}

func TestRapidComposedSafeNeverExceedsNodeProof(t *testing.T) {
	f := newCwdProofFixture(t)
	cfg := externalGateMetadata()
	classify := nodeExternalClassifier(cfg)
	rapid.Check(t, func(rt *rapid.T) {
		base := rapid.SampledFrom([]string{
			"git log", "ls", "git status", "cat a.go",
			`example-api GET /me`, `lark-cli docs +fetch --doc "https://example.test/doc/AAA"`,
		}).Draw(rt, "base")
		prefix := rapid.SampledFrom([]string{"", "cd sub && ", "cd . && "}).Draw(rt, "prefix")
		effect := rapid.SampledFrom([]string{
			"", " > o.txt", " | sh", " && rm -rf sub", " $(id)",
			`; example-api POST /messages '{}'`, `; lark-cli api POST /open-apis/im/v1/messages --data '{}'`,
		}).Draw(rt, "effect")
		command := prefix + base + effect
		raw, _ := json.Marshal(map[string]string{"command": command})
		_, nodeRead, _ := secgate.ReadPathsWithDispatch("Bash", raw, f.root, f.root, true, classify)
		safe := composedWithClassifier(t, command, f.root, f.root, classify)
		// The hub's final auto-allow is the node's exact-input strict proof AND
		// its own parse; it can never exceed the node proof.
		if safe && !nodeRead {
			rt.Fatalf("composed safe=%v but node read=%v for %q", safe, nodeRead, command)
		}
		if effect != "" && safe {
			rt.Fatalf("shell/controlled effect auto-allowed: %q", command)
		}
	})
}

func TestControlledCommandUnderSubdirDriftStaysGatebound(t *testing.T) {
	f := newCwdProofFixture(t)
	classify := nodeExternalClassifier(externalGateMetadata())
	// A configured read-only gate command is proven even from the subdir cwd.
	if !composedWithClassifier(t, `example-api GET /me`, f.sub, f.root, classify) {
		t.Fatal("configured read-only gate command in subdir should be proven")
	}
	// A controlled write / outbound POST is never auto-allowed.
	if composedWithClassifier(t, `example-api POST /messages '{}'`, f.sub, f.root, classify) {
		t.Fatal("controlled POST must not be auto-allowed")
	}
}
