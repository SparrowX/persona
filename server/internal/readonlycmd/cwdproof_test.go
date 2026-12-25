package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

func proofRaw(t *testing.T, command string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// proofFixture builds a workspace with a sub-repository, an in-workspace
// symlink tree and an outside target for escape counterexamples.
type proofFixture struct {
	root    string
	sub     string
	deep    string
	sibling string
	out     string
	linkIn  string
	linkOut string
}

func newProofFixture(t *testing.T) proofFixture {
	t.Helper()
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	deep := filepath.Join(sub, "deep")
	sibling := filepath.Join(root, "sibling")
	out := t.TempDir()
	for _, d := range []string{root, sub, deep, sibling, filepath.Join(root, "src"), out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sub, "a.go"), []byte("package sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "b.go"), []byte("package deep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "c.go"), []byte("package sibling\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkIn := filepath.Join(root, "link-in")
	if err := os.Symlink(sub, linkIn); err != nil {
		t.Fatal(err)
	}
	linkOut := filepath.Join(root, "link-out")
	if err := os.Symlink(out, linkOut); err != nil {
		t.Fatal(err)
	}
	return proofFixture{root: root, sub: sub, deep: deep, sibling: sibling, out: out, linkIn: linkIn, linkOut: linkOut}
}

func TestWithinPhysicalRootSubtree(t *testing.T) {
	f := newProofFixture(t)
	cases := []struct {
		name  string
		child string
		root  string
		want  bool
	}{
		{"equal", f.root, f.root, true},
		{"deep subdir", f.deep, f.root, true},
		{"through internal symlink", f.linkIn, f.root, true},
		{"outside sibling", f.out, f.root, false},
		{"through escape symlink", f.linkOut, f.root, false},
		{"relative child rejected", "sub", f.root, false},
		{"relative root rejected", f.sub, "root", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WithinPhysicalRoot(tc.child, tc.root); got != tc.want {
				t.Fatalf("WithinPhysicalRoot(%q,%q)=%v want %v", tc.child, tc.root, got, tc.want)
			}
		})
	}
}

func TestWorkspaceReadAtSubdirDrift(t *testing.T) {
	f := newProofFixture(t)
	// The hook runs inside the subdirectory while the card/launch root is the
	// workspace root. Ordinary inspections must stay proven.
	allowed := []struct {
		name    string
		command string
		execCwd string
	}{
		{"git log in sub", "git log", f.sub},
		{"git rev-parse in sub", "git rev-parse", f.sub},
		{"git diff in sub", "git diff", f.sub},
		{"git grep in sub", "git grep HEAD -- .", f.sub},
		{"bare ls in sub", "ls", f.sub},
		{"ls dot in sub", "ls .", f.sub},
		{"cat nested file", "cat deep/b.go", f.sub},
		{"internal symlink listing", "ls link-in", f.root},
		{"cd into sub then git", "cd sub && git status", f.root},
		{"cd into deep then cat", "cd sub/deep && cat b.go", f.root},
		{"cd chain returns to root", "cd sub && cd .. && ls", f.root},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if !WorkspaceReadAt(proofRaw(t, tc.command), tc.execCwd, f.root, nil) {
				t.Fatalf("WorkspaceReadAt should prove %q at %q", tc.command, tc.execCwd)
			}
		})
	}
}

func TestWorkspaceReadAtFailClosedCounterexamples(t *testing.T) {
	f := newProofFixture(t)
	denied := []struct {
		name    string
		command string
		execCwd string
	}{
		{"write redirect", "git log > out.txt", f.root},
		{"append redirect", "git log >> out.txt", f.root},
		{"pipe to shell", "git log | sh", f.root},
		{"tee write", "git log | tee out.txt", f.root},
		{"rm", "rm -rf sub", f.root},
		{"mkdir", "mkdir newdir", f.root},
		{"command substitution", "echo $(whoami)", f.root},
		{"backtick substitution", "echo `whoami`", f.root},
		{"env injection", "PATH=/tmp/x git log", f.root},
		{"absolute etc cd", "cd /etc && ls", f.root},
		{"dotdot escape cd", "cd ../../../../etc && ls", f.root},
		{"escape symlink cd", "cd link-out && ls", f.root},
		{"escape symlink read", "cat link-out/secret", f.root},
		{"cd into missing dir", "cd does-not-exist && ls", f.root},
		{"bare cd home", "cd && ls", f.root},
		{"cd dash oldpwd", "cd - && ls", f.root},
		{"cd variable", "cd $HOME && ls", f.root},
		{"cd tilde", "cd ~ && ls", f.root},
		{"pipe cd chain", "cd sub | cat", f.root},
		{"or cd chain", "cd /etc || cd .", f.root},
	}
	for _, tc := range denied {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			if WorkspaceReadAt(proofRaw(t, tc.command), tc.execCwd, f.root, nil) {
				t.Fatalf("WorkspaceReadAt must not prove %q at %q", tc.command, tc.execCwd)
			}
		})
	}
}

func TestSafeCardWithNodeReadProofRequiresProof(t *testing.T) {
	f := newProofFixture(t)
	legal := "cd sub && git status"
	raw := proofRaw(t, legal)
	// Without the node proof the card parser keeps rejecting cd chains.
	if SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, false) {
		t.Fatal("cd chain accepted without node read proof")
	}
	// With the node proof the hub independently validates the chain.
	if !SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, true) {
		t.Fatal("legal literal cd chain rejected even with node proof")
	}
	// A write/effect stays rejected even if a proof flag is supplied.
	for _, cmd := range []string{
		"git log > out.txt",
		"rm -rf sub",
		"echo $(id)",
		"cd /etc && ls",
		"cd $HOME && ls",
		"cd sub | sh",
	} {
		if SafeCardWithNodeReadProof(proofRaw(t, cmd), f.root, f.root, false, nil, true) {
			t.Fatalf("hub chain parser accepted dangerous command %q despite proof", cmd)
		}
	}
}

func TestRapidWorkspaceReadAtNeverProvesEffects(t *testing.T) {
	f := newProofFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		base := rapid.SampledFrom([]string{
			"git log", "git diff", "git status", "ls", "ls -la", "cat sub/a.go",
			"rg package sub", "pwd",
		}).Draw(rt, "base")
		effect := rapid.SampledFrom([]string{
			" > out.txt", " >> out.txt", " | sh", " | tee out.txt",
			"; rm -rf sub", " && mkdir x", " $(whoami)", " `id`",
		}).Draw(rt, "effect")
		command := base + effect
		if WorkspaceReadAt(proofRaw(t, command), f.root, f.root, nil) {
			rt.Fatalf("side-effect command proved: %q", command)
		}
	})
}

func TestRapidWorkspaceReadAtSubdirCwdInvariant(t *testing.T) {
	f := newProofFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		execCwd := rapid.SampledFrom([]string{f.root, f.sub, f.deep, f.linkIn}).Draw(rt, "execCwd")
		command := rapid.SampledFrom([]string{
			"git log", "git diff --name-only", "ls", "ls .", "pwd",
		}).Draw(rt, "command")
		proven := WorkspaceReadAt(proofRaw(t, command), execCwd, f.root, nil)
		// Every chosen exec cwd is physically inside the root; the ordinary
		// read-only commands must therefore stay proven.
		if !proven {
			rt.Fatalf("ordinary read %q at %q not proven", command, execCwd)
		}
	})
}

func TestRapidCardChainProofNeverAdmitsShellEffects(t *testing.T) {
	f := newProofFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		dir := rapid.SampledFrom([]string{".", "sub", "sub/deep", "src", "link-in", "link-out", "/etc", "../../../../etc"}).Draw(rt, "dir")
		base := rapid.SampledFrom([]string{"git status", "ls", "cat a.go", "pwd"}).Draw(rt, "base")
		effect := rapid.SampledFrom([]string{"", " > o.txt", " | sh", " && rm -rf sub", " $(id)"}).Draw(rt, "effect")
		command := "cd " + dir + " && " + base + effect
		raw := proofRaw(t, command)
		read := WorkspaceReadAt(raw, f.root, f.root, nil)
		dangerous := effect != "" || dir == "link-out" || dir == "/etc" || dir == "../../../../etc"
		if dangerous && read {
			rt.Fatalf("node physical proof accepted dangerous command %q", command)
		}
		// Without a node proof the strict card parser keeps rejecting every cd.
		if SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, false) {
			rt.Fatalf("cd chain admitted without node proof: %q", command)
		}
		// With the proof flag, the lexical Hub parser still rejects shell effects
		// and lexical escapes. Symlink-named landings are invisible to the Hub and
		// are gated by the node's physical read proof at the composition layer.
		lexicalEscape := dir == "/etc" || dir == "../../../../etc"
		if (effect != "" || lexicalEscape) && SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, true) {
			rt.Fatalf("card chain parser admitted effect/lexical-escape: %q", command)
		}
	})
}

func TestCardChainUsesExecCwdBase(t *testing.T) {
	f := newProofFixture(t)
	// The shell cwd drifts into <root>/sub while the card root stays <root>.
	for _, command := range []string{
		"cd .. && ls",
		"cd ../sibling && git status",
		"cd ../sibling && cat c.go",
	} {
		raw := proofRaw(t, command)
		if !WorkspaceReadAt(raw, f.sub, f.root, nil) {
			t.Fatalf("node proof should pass %q from %s", command, f.sub)
		}
		if !SafeCardWithNodeReadProof(raw, f.root, f.sub, false, nil, true) {
			t.Fatalf("exec-cwd chain %q from %s rejected by the hub parser", command, f.sub)
		}
	}
	// Every escaping or missing-base case stays rejected even with a proof flag.
	for _, tc := range []struct {
		name, command, exec string
	}{
		{"two levels up escapes root", "cd ../.. && ls", f.sub},
		{"old node without exec cwd uses card root", "cd .. && ls", ""},
		{"out-of-root exec cwd falls back to card root", "cd .. && ls", f.out},
	} {
		if SafeCardWithNodeReadProof(proofRaw(t, tc.command), f.root, tc.exec, false, nil, true) {
			t.Fatalf("%s: accepted %q with exec=%q", tc.name, tc.command, tc.exec)
		}
	}
}

func TestRapidCardChainExecCwdBoundary(t *testing.T) {
	f := newProofFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		exec := rapid.SampledFrom([]string{f.root, f.sub, f.deep}).Draw(rt, "exec")
		target := rapid.SampledFrom([]string{".", "..", "../..", "../../..", "sub", "sibling", "../sibling"}).Draw(rt, "target")
		command := "cd " + target + " && ls"
		raw := proofRaw(t, command)
		landing := filepath.Clean(filepath.Join(exec, target))
		lexicallyInside := within(landing, f.root)
		read := WorkspaceReadAt(raw, exec, f.root, nil)
		// The composed decision always requires the node proof.
		composed := SafeCardWithNodeReadProof(raw, f.root, exec, false, nil, read)
		if composed && !read {
			rt.Fatalf("composed chain allowed without node proof: %q", command)
		}
		// The Hub independently rejects any landing outside the card root even if
		// a proof flag is supplied.
		if !lexicallyInside && SafeCardWithNodeReadProof(raw, f.root, exec, false, nil, true) {
			rt.Fatalf("hub accepted out-of-root landing %q for %q", landing, command)
		}
		// When the node proves the in-root chain, the Hub agrees.
		if lexicallyInside && read && !composed {
			rt.Fatalf("hub rejected proven in-root chain %q from %s", command, exec)
		}
	})
}
