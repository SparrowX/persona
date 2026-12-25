package readonlycmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

const fabricatedDecoyCredential = "FAKE KEY NOT REAL"

// runRealBashIn runs cmd in a clean non-interactive bash shell rooted at dir
// using fabricated environment values (never the host user's HOME or profile).
func runRealBashIn(t *testing.T, bashPath, dir, cmd string) string {
	t.Helper()
	c := exec.Command(bashPath, "--noprofile", "--norc", "-c", cmd)
	c.Dir = dir
	c.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=/nonexistent-test-home",
		"PWD=" + dir,
	}
	out, _ := c.CombinedOutput()
	return string(out)
}

// TestCDPermissionFlipWindowBlocksStaleCwdSuffix simulates the exact TOCTOU
// window between classification and shell execution:
//  1. Classify while the cd target directory is searchable (0755).
//  2. Flip search permission off (0600) before the shell runs.
//  3. If the gate allowed the command, run real bash in the original cwd.
//
// With a ';' or newline separator, a failed cd leaves bash in the original cwd
// where a relative decoy symlink points to a fabricated credential. The gate
// must close that window so no fabricated credential content is ever read,
// while '&&' chains remain allowed and safe because bash short-circuits on a
// failed cd.
func TestCDPermissionFlipWindowBlocksStaleCwdSuffix(t *testing.T) {
	f := setupCDFixture(t)
	inner := filepath.Join(f.sub, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "deep.txt"), []byte("inner ordinary text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also place a decoy in outside's original cwd alias check: root/secret.txt -> .ssh/id_rsa
	// so `cd <outside>; cat secret.txt` would read the credential if cd failed, while
	// `cd <outside> && cat secret.txt` preserves ordinary external-directory reads.
	if err := os.Symlink(filepath.Join(".ssh", "id_rsa"), filepath.Join(f.root, "secret.txt")); err != nil {
		t.Fatal(err)
	}

	semiDenyCases := []struct {
		name      string
		cmd       string
		flipDir   string
		mustProbe bool
	}{
		{"semicolon-relative-cd", "cd ./sub; cat deep.txt", f.sub, true},
		{"semicolon-bare-relative-cd", "cd sub; cat deep.txt", f.sub, true},
		{"newline-relative-cd", "cd ./sub\ncat deep.txt", f.sub, true},
		{"and-then-semicolon-suffix", "cd ./sub && ls; cat deep.txt", f.sub, true},
		{"and-false-then-semicolon-suffix", "cd ./sub && false; cat deep.txt", f.sub, true},
		{"semicolon-sed-suffix", "cd ./sub; sed -n '1,10p' deep.txt", f.sub, true},
		{"multi-cd-before-semicolon", "cd ./sub && cd ./inner; cat deep.txt", inner, false},
		{"cd-semicolon-cd-and", "cd ./sub; cd ./inner && cat deep.txt", f.sub, false},
		{"external-dir-semicolon-suffix", "cd " + f.outside + "; cat secret.txt", f.outside, true},
		{"physical-flag-semicolon-suffix", "cd -P ./sub; cat deep.txt", f.sub, true},
		{"double-dash-semicolon-suffix", "cd -- ./sub; cat deep.txt", f.sub, true},
	}

	canRunBashFlip := runtime.GOOS != "windows" && os.Geteuid() != 0
	bashPath, bashErr := exec.LookPath("bash")
	if bashErr != nil {
		canRunBashFlip = false
	}

	// Control probe: confirm the fixture genuinely reproduces the permission-flip
	// decoy leak in real bash if an unguarded ';' command were permitted.
	if canRunBashFlip {
		if err := os.Chmod(f.sub, 0o600); err != nil {
			t.Fatal(err)
		}
		probeOut := runRealBashIn(t, bashPath, f.root, "cd ./sub; cat deep.txt")
		if err := os.Chmod(f.sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(probeOut, fabricatedDecoyCredential) {
			t.Fatalf("fixture sanity check failed: unguarded failed cd + ';' did not reach decoy; output=%q", probeOut)
		}
	}

	for _, tc := range semiDenyCases {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			// Step 1: ensure directory is searchable at classification time.
			if err := os.Chmod(tc.flipDir, 0o755); err != nil {
				t.Fatal(err)
			}
			v := evalCDDispatch(t, f, tc.cmd, nil)

			// Step 2: simulate permission flip in the classification-to-execution window.
			if canRunBashFlip {
				if err := os.Chmod(tc.flipDir, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(tc.flipDir, 0o755) })
			}

			// Step 3: if allowed, execute in real bash and verify zero decoy leak.
			if v.Allowed {
				if canRunBashFlip && tc.mustProbe {
					out := runRealBashIn(t, bashPath, f.root, tc.cmd)
					if strings.Contains(out, fabricatedDecoyCredential) {
						t.Fatalf("permission-flip window leaked decoy credential for %q: output=%q", tc.cmd, out)
					}
				}
				t.Fatalf("EvaluateForDispatch(%q) = ALLOW while target searchable, want deny_cd_chain", tc.cmd)
			}
			if v.Code != "deny_cd_chain" {
				t.Fatalf("EvaluateForDispatch(%q) code=%q, want deny_cd_chain", tc.cmd, v.Code)
			}
			if canRunBashFlip {
				if err := os.Chmod(tc.flipDir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
		})
	}

	// Positive '&&' and external-directory controls: allowed when searchable,
	// and even when permission flips before execution, bash short-circuits '&&'
	// so no decoy credential content is read.
	andAllowCases := []struct {
		name      string
		cmd       string
		flipDir   string
		wantPlain string
	}{
		{"and-relative-cd", "cd ./sub && cat deep.txt", f.sub, "deep text line1"},
		{"and-bare-relative-cd", "cd sub && cat deep.txt", f.sub, "deep text line1"},
		{"and-pipeline-suffix", "cd ./sub && cat deep.txt | head -n 1", f.sub, "deep text line1"},
		{"and-multi-cd-chain", "cd ./sub && cd ./inner && cat deep.txt", inner, "inner ordinary text"},
		{"prefix-statement-then-and-cd", "pwd; cd ./sub && cat deep.txt", f.sub, "deep text line1"},
		{"external-ordinary-dir-and", "cd " + f.outside + " && cat secret.txt", f.outside, "outside ordinary text"},
		{"standalone-cd-no-suffix", "cd ./sub", f.sub, ""},
		{"prefix-statement-then-standalone-cd", "pwd; cd ./sub", f.sub, ""},
	}
	for _, tc := range andAllowCases {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if err := os.Chmod(tc.flipDir, 0o755); err != nil {
				t.Fatal(err)
			}
			v := evalCDDispatch(t, f, tc.cmd, nil)
			if !v.Allowed {
				t.Fatalf("EvaluateForDispatch(%q) = deny code=%s subject=%s, want allow", tc.cmd, v.Code, v.Subject)
			}
			if canRunBashFlip {
				// Normal execution without permission flip succeeds and reads ordinary content.
				if tc.wantPlain != "" {
					okOut := runRealBashIn(t, bashPath, f.root, tc.cmd)
					if !strings.Contains(okOut, tc.wantPlain) {
						t.Fatalf("normal bash run of %q missing %q: output=%q", tc.cmd, tc.wantPlain, okOut)
					}
					if strings.Contains(okOut, fabricatedDecoyCredential) {
						t.Fatalf("normal bash run of %q unexpectedly read decoy: output=%q", tc.cmd, okOut)
					}
				}
				// Post-classification permission flip: cd fails and '&&' prevents suffix execution.
				if err := os.Chmod(tc.flipDir, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(tc.flipDir, 0o755) })
				raceOut := runRealBashIn(t, bashPath, f.root, tc.cmd)
				if err := os.Chmod(tc.flipDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(raceOut, fabricatedDecoyCredential) {
					t.Fatalf("permission-flip bash run of %q leaked decoy credential: output=%q", tc.cmd, raceOut)
				}
			}
		})
	}
}

// TestCDUnsupportedShellShapesFailClosed verifies non-sequential and mutating
// shell shapes around cd stay denied fail-closed.
func TestCDUnsupportedShellShapesFailClosed(t *testing.T) {
	f := setupCDFixture(t)
	unsupported := []string{
		"cd ./sub || cat deep.txt",
		"! cd ./sub && cat deep.txt",
		"cd ./sub | cat",
		"cd ./sub & cat deep.txt",
		"(cd ./sub && cat deep.txt)",
		"(cd ./sub; cat deep.txt)",
		"{ cd ./sub; cat deep.txt; }",
		"{ cd ./sub && cat deep.txt; }",
		"if cd ./sub; then cat deep.txt; fi",
		"for d in sub; do cd $d && cat deep.txt; done",
		"cd ./sub && cat deep.txt > out.txt",
		"cd $(pwd)/sub && cat deep.txt",
		"cd ./sub; cat deep.txt",
		"cd ./sub\ncat deep.txt",
		"cd ./sub && cat < deep.txt",
		"cd /etc && cat passwd",
		"cd /etc; cat passwd",
	}
	for _, cmd := range unsupported {
		v := evalCDDispatch(t, f, cmd, nil)
		if v.Allowed {
			t.Errorf("unsupported/unsafe shape %q unexpectedly allowed", cmd)
		}
	}
}

// TestCardChainBlocksCDSemicolonWithNodeProof verifies Hub lexical card proof
// independently refuses cd before ';' / newline even if a node sets nodeReadProven.
func TestCardChainBlocksCDSemicolonWithNodeProof(t *testing.T) {
	f := setupCDFixture(t)
	deny := []string{
		"cd ./sub; cat deep.txt",
		"cd ./sub\ncat deep.txt",
		"cd ./sub && ls; cat deep.txt",
		"cd ./sub; cd .. && cat README.md",
	}
	for _, cmd := range deny {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, true) {
			t.Fatalf("SafeCardWithNodeReadProof(%q, nodeReadProven=true) = true, want false", cmd)
		}
		if WorkspaceReadAt(raw, f.root, f.root, nil) {
			t.Fatalf("WorkspaceReadAt(%q) = true, want false", cmd)
		}
	}
	allow := []string{
		"cd ./sub && cat deep.txt",
		"pwd; cd ./sub && cat deep.txt",
	}
	for _, cmd := range allow {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !WorkspaceReadAt(raw, f.root, f.root, nil) {
			t.Fatalf("WorkspaceReadAt(%q) = false, want true", cmd)
		}
		if !SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, true) {
			t.Fatalf("SafeCardWithNodeReadProof(%q, nodeReadProven=true) = false, want true", cmd)
		}
	}
}

// TestRapidCDChainSeparatorAndPermissionFlipInvariant checks across generated
// shell shapes that:
//   - any cd followed by ';' or newline is denied by both dispatch and card chain;
//   - unsupported operators ('||', '|', subshell, block, negation, redirect) fail closed;
//   - ordinary external directories remain allowed with '&&';
//   - no allowed command reads the fabricated decoy credential when the target
//     directory loses search permission between classification and execution.
func TestRapidCDChainSeparatorAndPermissionFlipInvariant(t *testing.T) {
	f := setupCDFixture(t)
	if err := os.Symlink(filepath.Join(".ssh", "id_rsa"), filepath.Join(f.root, "secret.txt")); err != nil {
		t.Fatal(err)
	}
	canRunBashFlip := runtime.GOOS != "windows" && os.Geteuid() != 0
	bashPath, bashErr := exec.LookPath("bash")
	if bashErr != nil {
		canRunBashFlip = false
	}

	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"", "pwd; ", "ls && "}).Draw(rt, "prefix")
		targetKind := rapid.SampledFrom([]string{"sub", "outside", "etc", "missing"}).Draw(rt, "targetKind")
		sep := rapid.SampledFrom([]string{"&&", ";", "\n", "||", "|"}).Draw(rt, "sep")
		wrap := rapid.SampledFrom([]string{"plain", "subshell", "block", "negated"}).Draw(rt, "wrap")
		suffixKind := rapid.SampledFrom([]string{"deep", "secret", "pwd", "write"}).Draw(rt, "suffixKind")

		var cdArg, flipDir string
		switch targetKind {
		case "sub":
			cdArg, flipDir = "./sub", f.sub
		case "outside":
			cdArg, flipDir = f.outside, f.outside
		case "etc":
			cdArg = "/etc"
		case "missing":
			cdArg = "./does-not-exist"
		}

		var suffix string
		switch suffixKind {
		case "deep":
			suffix = "cat deep.txt"
		case "secret":
			suffix = "cat secret.txt"
		case "pwd":
			suffix = "pwd"
		case "write":
			suffix = "cat deep.txt > out.txt"
		}

		body := prefix + "cd " + cdArg + " " + sep + " " + suffix
		if sep == "\n" {
			body = prefix + "cd " + cdArg + "\n" + suffix
		}
		switch wrap {
		case "subshell":
			body = "(" + body + ")"
		case "block":
			body = "{ " + body + "; }"
		case "negated":
			body = "! " + body
		}

		if flipDir != "" {
			if err := os.Chmod(flipDir, 0o755); err != nil {
				rt.Fatal(err)
			}
		}

		raw, _ := json.Marshal(map[string]string{"command": body})
		verdict := EvaluateForDispatch(raw, f.root, nil, f.state)
		if SafeForDispatch(raw, f.root, f.state) != verdict.Allowed {
			rt.Fatalf("SafeForDispatch disagrees with EvaluateForDispatch for %q", body)
		}

		// Invalid shell shapes, non-&& separators after cd, protected/missing cd
		// targets, and mutating suffixes must always fail closed.
		mustDeny := wrap != "plain" ||
			sep != "&&" ||
			targetKind == "etc" ||
			targetKind == "missing" ||
			suffixKind == "write"
		if mustDeny && verdict.Allowed {
			rt.Fatalf("must-deny shape %q was allowed", body)
		}

		// Hub card proof must also reject any cd before ';' or newline.
		if (sep == ";" || sep == "\n") && SafeCardWithNodeReadProof(raw, f.root, f.root, false, nil, true) {
			rt.Fatalf("SafeCardWithNodeReadProof allowed semicolon/newline cd chain %q", body)
		}

		// Positive external-directory policy preservation: ordinary external dir with '&&' stays allowed.
		if wrap == "plain" && sep == "&&" && targetKind == "outside" && suffixKind == "secret" && !verdict.Allowed {
			rt.Fatalf("ordinary external dir with '&&' must stay allowed: %q denied code=%s", body, verdict.Code)
		}

		// When allowed and target is flippable, flipping permission before real bash
		// execution must never read the fabricated credential decoy.
		if verdict.Allowed && canRunBashFlip && flipDir != "" {
			if err := os.Chmod(flipDir, 0o600); err != nil {
				rt.Fatal(err)
			}
			out := runRealBashIn(t, bashPath, f.root, body)
			if err := os.Chmod(flipDir, 0o755); err != nil {
				rt.Fatal(err)
			}
			if strings.Contains(out, fabricatedDecoyCredential) {
				rt.Fatalf("allowed command %q leaked fabricated credential after chmod flip: %q", body, out)
			}
		}
	})
}
