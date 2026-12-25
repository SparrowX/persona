package secgate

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

const testDecoySecret = "FAKE-CREDENTIAL-SECGATE-DECOY"

type cdRaceFixture struct {
	root    string
	sub     string
	outside string
	state   string
}

func setupCDRaceFixture(t *testing.T) cdRaceFixture {
	t.Helper()
	base := t.TempDir()
	f := cdRaceFixture{
		root:    filepath.Join(base, "root"),
		sub:     filepath.Join(base, "root", "sub"),
		outside: filepath.Join(base, "outside"),
		state:   filepath.Join(base, "state"),
	}
	for _, d := range []string{f.root, f.sub, filepath.Join(f.root, ".ssh"), f.outside, f.state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range map[string]string{
		filepath.Join(f.root, "README.md"):      "# root\n",
		filepath.Join(f.sub, "deep.txt"):        "safe sub content\n",
		filepath.Join(f.outside, "plain.txt"):   "safe outside content\n",
		filepath.Join(f.root, ".ssh", "id_rsa"): testDecoySecret + "\n",
		filepath.Join(f.state, "runtime.state"): "state\n",
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(f.root, "deep.txt"):  filepath.Join(".ssh", "id_rsa"),
		filepath.Join(f.root, "plain.txt"): filepath.Join(".ssh", "id_rsa"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func runBashIsolated(t *testing.T, bashPath, dir, cmd string) string {
	t.Helper()
	c := exec.Command(bashPath, "--noprofile", "--norc", "-c", cmd)
	c.Dir = dir
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent-test-home", "PWD=" + dir}
	out, _ := c.CombinedOutput()
	return string(out)
}

// TestEvaluateDispatchReadonlyCDPermissionFlipBoundary exercises the secgate
// PreToolUse dispatch boundary across a simulated permission flip between
// classification and bash execution.
func TestEvaluateDispatchReadonlyCDPermissionFlipBoundary(t *testing.T) {
	f := setupCDRaceFixture(t)
	canFlip := runtime.GOOS != "windows" && os.Geteuid() != 0
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		canFlip = false
	}

	lookup := func() (string, bool, bool) { return f.root, true, true }
	bashRaw := func(cmd string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return raw
	}

	for _, tc := range []struct {
		name    string
		cmd     string
		flipDir string
	}{
		{"semicolon-in-root", "cd ./sub; cat deep.txt", f.sub},
		{"newline-in-root", "cd ./sub\ncat deep.txt", f.sub},
		{"and-then-semicolon", "cd ./sub && ls; cat deep.txt", f.sub},
		{"semicolon-external-dir", "cd " + f.outside + "; cat plain.txt", f.outside},
	} {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			if err := os.Chmod(tc.flipDir, 0o755); err != nil {
				t.Fatal(err)
			}
			v, enforced := EvaluateDispatchReadonly("PreToolUse", "sess-ro", "Bash", "", bashRaw(tc.cmd), f.root, false, true, lookup, nil, nil, f.state)
			if !enforced {
				t.Fatal("expected readonly enforcement")
			}
			if v.Allowed {
				if canFlip {
					_ = os.Chmod(tc.flipDir, 0o600)
					out := runBashIsolated(t, bashPath, f.root, tc.cmd)
					_ = os.Chmod(tc.flipDir, 0o755)
					if strings.Contains(out, testDecoySecret) {
						t.Fatalf("PreToolUse allowed %q and permission flip leaked decoy: %q", tc.cmd, out)
					}
				}
				t.Fatalf("EvaluateDispatchReadonly(%q) = allow, want deny_cd_chain", tc.cmd)
			}
			if v.Code != "deny_cd_chain" {
				t.Fatalf("EvaluateDispatchReadonly(%q) code=%q, want deny_cd_chain", tc.cmd, v.Code)
			}
			// Gate 2 PermissionRequest proof must also stay false.
			if _, read, _ := ReadPathsWithDispatch("Bash", bashRaw(tc.cmd), f.root, f.root, true, nil); read {
				t.Fatalf("ReadPathsWithDispatch(%q) = true, want false", tc.cmd)
			}
		})
	}

	// '&&' chains stay allowed for both in-root and ordinary external directories,
	// and never leak decoy content if permission flips before bash executes.
	for _, tc := range []struct {
		name         string
		cmd          string
		flipDir      string
		wantInRoot   bool
		wantReadable string
	}{
		{"and-in-root", "cd ./sub && cat deep.txt", f.sub, true, "safe sub content"},
		{"and-external-dir", "cd " + f.outside + " && cat plain.txt", f.outside, false, "safe outside content"},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if err := os.Chmod(tc.flipDir, 0o755); err != nil {
				t.Fatal(err)
			}
			v, enforced := EvaluateDispatchReadonly("PreToolUse", "sess-ro", "Bash", "", bashRaw(tc.cmd), f.root, false, true, lookup, nil, nil, f.state)
			if !enforced || !v.Allowed {
				t.Fatalf("EvaluateDispatchReadonly(%q) = (%+v, enforced=%v), want allowed", tc.cmd, v, enforced)
			}
			_, read, _ := ReadPathsWithDispatch("Bash", bashRaw(tc.cmd), f.root, f.root, true, nil)
			if read != tc.wantInRoot {
				t.Fatalf("ReadPathsWithDispatch(%q) = %v, want %v", tc.cmd, read, tc.wantInRoot)
			}
			if canFlip {
				okOut := runBashIsolated(t, bashPath, f.root, tc.cmd)
				if !strings.Contains(okOut, tc.wantReadable) {
					t.Fatalf("normal run of %q missing %q: %q", tc.cmd, tc.wantReadable, okOut)
				}
				if err := os.Chmod(tc.flipDir, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(tc.flipDir, 0o755) })
				raceOut := runBashIsolated(t, bashPath, f.root, tc.cmd)
				if err := os.Chmod(tc.flipDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(raceOut, testDecoySecret) {
					t.Fatalf("permission flip on %q leaked decoy: %q", tc.cmd, raceOut)
				}
			}
		})
	}
}

func TestRapidSecgateReadonlyCDSeparatorPolicy(t *testing.T) {
	f := setupCDRaceFixture(t)
	lookup := func() (string, bool, bool) { return f.root, true, true }
	rapid.Check(t, func(rt *rapid.T) {
		target := rapid.SampledFrom([]string{"./sub", f.outside, "/etc"}).Draw(rt, "target")
		sep := rapid.SampledFrom([]string{"&&", ";", "\n", "||", "|"}).Draw(rt, "sep")
		file := rapid.SampledFrom([]string{"deep.txt", "plain.txt"}).Draw(rt, "file")

		cmd := "cd " + target + " " + sep + " cat " + file
		if sep == "\n" {
			cmd = "cd " + target + "\ncat " + file
		}
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		v, enforced := EvaluateDispatchReadonly("PreToolUse", "sess-ro", "Bash", "", raw, f.root, false, true, lookup, nil, nil, f.state)
		if !enforced {
			rt.Fatal("PreToolUse with reqReadonly must always enforce")
		}
		if (sep != "&&" || target == "/etc") && v.Allowed {
			rt.Fatalf("EvaluateDispatchReadonly allowed unsafe cd form %q", cmd)
		}
		if sep != "&&" {
			if _, read, _ := ReadPathsWithDispatch("Bash", raw, f.root, f.root, true, nil); read {
				rt.Fatalf("ReadPathsWithDispatch proved non-&& cd form %q", cmd)
			}
		}
		if target == f.outside && sep == "&&" && file == "plain.txt" && !v.Allowed {
			rt.Fatalf("ordinary external dir with && must remain allowed: %q denied %+v", cmd, v)
		}
	})
}
