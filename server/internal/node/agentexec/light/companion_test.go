package light

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBridgeErrorLinesExtractsErrorHead(t *testing.T) {
	lines := []string{
		"some benign line",
		"SyntaxError: Unexpected token",
		"    at foo (bar.js:1:2)",
	}
	got := BridgeErrorLines(lines)
	if !strings.HasPrefix(got, "SyntaxError: Unexpected token") {
		t.Fatalf("error head not extracted: %q", got)
	}
	if strings.Contains(got, "at foo") {
		t.Fatalf("stack frame should be left out: %q", got)
	}
}

func TestBridgeErrorLinesFallsBackToLastRealLine(t *testing.T) {
	got := BridgeErrorLines([]string{"Node.js v22.0.0", "at Object.<anonymous>", "bridge refused to start"})
	if got != "bridge refused to start" {
		t.Fatalf("want last non-noise line, got %q", got)
	}
}

// What a bridge that exited printed about it: the last error Node.js or the bridge printed, with its message's other
// lines and without its stack or the object Node.js shows after it; else its last line that says anything.
func TestBridgeErrorLinesTable(t *testing.T) {
	long := strings.Repeat("é", 400)
	for _, c := range []struct {
		lines []string
		want  string
	}{
		{[]string{"paseo: connected to Paseo 0.15.4", "node:internal/modules/esm/resolve:873", "  throw new ERR_MODULE_NOT_FOUND(packageName, fileURLToPath(base), null);",
			"        ^", "", "Error [ERR_MODULE_NOT_FOUND]: Cannot find package 'ws' imported from /pkg/paseo/lib/ws.js",
			"    at packageResolve (node:internal/modules/esm/resolve:873:9)", "    at moduleResolve (node:internal/modules/esm/resolve:946:18) {",
			"  code: 'ERR_MODULE_NOT_FOUND'", "}", "", "Node.js v22.20.0"},
			"Error [ERR_MODULE_NOT_FOUND]: Cannot find package 'ws' imported from /pkg/paseo/lib/ws.js"},
		{[]string{"uncaught: Error: Paseo said no", "while it was asked twice", "    at onPaseo (file:///pkg/paseo/lib/bridge.js:540:11)"},
			"uncaught: Error: Paseo said no while it was asked twice"},
		{[]string{"persona: connected to the node", "paseo: away; leaving the node until it is back", ""}, "paseo: away; leaving the node until it is back"},
		{[]string{"boom", "(Use `node --trace-uncaught ...` to show where the exception was thrown)", "", "Node.js v22.20.0"}, "boom"},
		{[]string{long}, strings.Repeat("é", 300) + "…"},
		{[]string{"", "    "}, ""},
		{nil, ""},
	} {
		if got := BridgeErrorLines(c.lines); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.lines, got, c.want)
		}
	}
}

// A line longer than the buffer is cut and the lines after it still come (#3959): the program's log is read to its end.
func TestLogLinesReadsPastALongLine(t *testing.T) {
	var got []string
	long := strings.Repeat("y", 2<<20) // past any buffer the reader may have
	LogLines(strings.NewReader("one\r\n"+long+"\n"+strings.Repeat("z", 3000)+"\ntwo"), func(l string) { got = append(got, l) })
	want := []string{"one", long[:2000] + "…", strings.Repeat("z", 2000) + "…", "two"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %d lines, want %d: %.60q", len(got), len(want), got)
	}
}

// An Electron app's binary is told by what Electron ships: on a Mac its framework in the app bundle (for the app's
// binary and a helper inside it), elsewhere resources/app.asar or resources/app beside the binary.
func TestElectronAppLayouts(t *testing.T) {
	root := t.TempDir()
	put := func(rel string) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if strings.HasSuffix(rel, "/") {
			_ = os.MkdirAll(p, 0o755)
			return p
		}
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, nil, 0o755)
		return p
	}
	put("Paseo.app/Contents/Frameworks/Electron Framework.framework/")
	put("opt/Paseo/resources/app.asar")
	put("win/Paseo/resources/app/")
	put("Other.app/Contents/Frameworks/Other Framework.framework/")
	for path, want := range map[string]bool{
		put("Paseo.app/Contents/MacOS/Paseo"):                                             true,
		put("Paseo.app/Contents/Frameworks/Paseo Helper.app/Contents/MacOS/Paseo Helper"): true,
		put("opt/Paseo/paseo"):                                                            true,
		put("win/Paseo/Paseo.exe"):                                                        true,
		put("bin/someapp"):                                                                false,
		put("Other.app/Contents/MacOS/Other"):                                             false,
	} {
		if IsElectronApp(path) != want {
			t.Errorf("%s: want %v", strings.TrimPrefix(path, root), want)
		}
	}
}

func TestPaseoAppPaths(t *testing.T) {
	got := AppPaths("darwin", "/Users/me")
	want := []string{"/Applications/Paseo.app/Contents/MacOS/Paseo", "/Users/me/Applications/Paseo.app/Contents/MacOS/Paseo"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := AppPaths("linux", "/home/me"); got != nil {
		t.Fatalf("on Linux: %q", got)
	}
}

func TestPaseoVersionNote(t *testing.T) {
	for v, outdated := range map[string]bool{"0.10.3": true, "0.14.9-beta.1": true, "0.15.0": false, "0.15.4": false,
		"1.0.0": false, "": false, "unknown": false, "v0.14.0": false} {
		if got := PaseoVersionNote(v) != ""; got != outdated {
			t.Errorf("%q: outdated %v", v, got)
		}
	}
}

func TestKiroBridgeArgsPassTheNodeProgram(t *testing.T) {
	program := filepath.Join(t.TempDir(), "home", ".persona", "bin", "persona-node")
	args := KiroBridgeArgs(filepath.Join(t.TempDir(), "pkg"), "/tmp/runtime.sock", "/usr/local/bin/kiro-cli", "builtin-kiro-1-1", program)
	i := slices.Index(args, "--personad-bin")
	if i < 0 || i+1 >= len(args) || args[i+1] != program {
		t.Fatalf("args %v: want --personad-bin %s", args, program)
	}
	noBin := KiroBridgeArgs("/pkg", "/tmp/runtime.sock", "/usr/local/bin/kiro-cli", "", "")
	if slices.Contains(noBin, "--instance") || slices.Contains(noBin, "--personad-bin") {
		t.Fatalf("optional flags should be omitted: %v", noBin)
	}
}

func TestOpencodeBridgeArgs(t *testing.T) {
	got := OpencodeBridgeArgs("/pkg", "/tmp/runtime.sock", "/usr/local/bin/opencode", "builtin-opencode-1-1", "/usr/local/bin/personad")
	want := []string{filepath.Join("/pkg", "opencode", "companion.mjs"), "--socket", "/tmp/runtime.sock", "--bin", "/usr/local/bin/opencode", "--personad-bin", "/usr/local/bin/personad", "--no-update", "--parent-stdin", "--instance", "builtin-opencode-1-1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	noInst := OpencodeBridgeArgs("/pkg", "/tmp/runtime.sock", "/usr/local/bin/opencode", "", "/usr/local/bin/personad")
	if slices.Contains(noInst, "--instance") {
		t.Fatalf("empty instance should be omitted: %v", noInst)
	}
}

func TestClipNote(t *testing.T) {
	long := strings.Repeat("a", 500)
	got := ClipNote(long)
	if len([]rune(got)) != 301 || !strings.HasSuffix(got, "…") {
		t.Fatalf("clip length wrong: %d", len([]rune(got)))
	}
	if ClipNote("short") != "short" {
		t.Fatal("short note should pass through")
	}
}

func TestVersionAtLeast(t *testing.T) {
	min := [3]int{0, 15, 0}
	if !VersionAtLeast("0.15.0", min) || !VersionAtLeast("0.16.2", min) || !VersionAtLeast("1.0.0", min) {
		t.Fatal("expected versions at/above min")
	}
	if VersionAtLeast("0.14.9", min) {
		t.Fatal("0.14.9 must be below min")
	}
	if VersionAtLeast("not-a-version", min) {
		t.Fatal("unparseable version must be false")
	}
}

func TestOtherSessionIDSanitizes(t *testing.T) {
	for _, c := range []struct{ agent, pane, want string }{
		{"opencode", "w1:p2", "opencode-w1-p2"},
		{"gemini", "w1:p5", "gemini-w1-p5"},
		{"Amp", "wC:p1", "amp-wc-p1"},
		{"x/y", "w1:p2", "x-y-w1-p2"},
	} {
		if got := OtherSessionID(c.agent, c.pane); got != c.want {
			t.Errorf("OtherSessionID(%s, %s) = %q, want %q", c.agent, c.pane, got, c.want)
		}
	}
	if got := OtherSessionID("a b", "x/y"); strings.ContainsAny(got, " /") {
		t.Fatalf("id not sanitized: %q", got)
	}
}

func TestFamilyIdentity(t *testing.T) {
	if !IsPiFamily("pi") || !IsPiFamily("omp") || IsPiFamily("claude") {
		t.Fatal("family predicate wrong")
	}
	if NoExtensionCode("omp") != "omp_no_extension" {
		t.Fatal("code wrong")
	}
	if !strings.Contains(NoExtensionNotice("omp"), "omp") {
		t.Fatal("omp notice missing")
	}
}

func TestHeadersParse(t *testing.T) {
	h := Headers("X-Test: yes\nBadLine\nX-Other: value\n")
	if h["X-Test"] != "yes" || h["X-Other"] != "value" || len(h) != 2 {
		t.Fatalf("headers parsed wrong: %+v", h)
	}
}

func TestModelIDStripsBracketSuffix(t *testing.T) {
	if modelID("claude-opus[1m]") != "claude-opus" {
		t.Fatal("bracket suffix not stripped")
	}
}
