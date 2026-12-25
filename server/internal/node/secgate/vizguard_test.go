package secgate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate"
)

func TestReadClaudeAndAgyBrainContainment(t *testing.T) {
	tmp := t.TempDir()

	// Claude session scope: <projects>/<project>/<sid>/visualizations/
	claudeTranscript := filepath.Join(tmp, "projects", "demo", "sess-1.jsonl")
	claudeVizDir := filepath.Join(tmp, "projects", "demo", "sess-1", "visualizations")
	if err := os.MkdirAll(claudeVizDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goodHTML := filepath.Join(claudeVizDir, "chart.html")
	goodSVG := filepath.Join(claudeVizDir, "diagram.svg")
	badExt := filepath.Join(claudeVizDir, "secret.txt")
	oversized := filepath.Join(claudeVizDir, "big.html")
	outside := filepath.Join(tmp, "outside.html")
	otherClaude := filepath.Join(tmp, "projects", "demo", "sess-2", "visualizations", "other.html")
	if err := os.MkdirAll(filepath.Dir(otherClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{
		goodHTML:    "<div>ok</div>",
		goodSVG:     "<svg></svg>",
		badExt:      "nope",
		oversized:   strings.Repeat("x", secgate.MaxBytes+1),
		outside:     "outside",
		otherClaude: "other",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	escapeLink := filepath.Join(claudeVizDir, "escape.html")
	_ = os.Symlink(outside, escapeLink)

	if got, err := secgate.ReadClaude(claudeTranscript, "sess-1", goodHTML); err != nil || got != "<div>ok</div>" {
		t.Fatalf("ReadClaude(html) = %q, %v", got, err)
	}
	if got, err := secgate.ReadClaude(claudeTranscript, "sess-1", goodSVG); err != nil || got != "<svg></svg>" {
		t.Fatalf("ReadClaude(svg) = %q, %v", got, err)
	}
	for name, path := range map[string]string{
		"bad-ext":       badExt,
		"oversized":     oversized,
		"outside":       outside,
		"other-session": otherClaude,
		"symlink":       escapeLink,
	} {
		if _, err := secgate.ReadClaude(claudeTranscript, "sess-1", path); err == nil {
			t.Errorf("ReadClaude(%s) unexpectedly succeeded", name)
		}
	}

	// Antigravity brain scope: <agyRoot>/brain/<conv>/
	agyRoot := filepath.Join(tmp, "agy")
	conv := "11111111-2222-4333-8444-555555555551"
	otherConv := "11111111-2222-4333-8444-555555555552"
	agyChart := filepath.Join(agyRoot, "brain", conv, "scratch", "perf.html")
	otherAgyChart := filepath.Join(agyRoot, "brain", otherConv, "perf.html")
	for _, p := range []string{agyChart, otherAgyChart} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("<h1>perf</h1>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	agyEscape := filepath.Join(agyRoot, "brain", conv, "escape.html")
	_ = os.Symlink(otherAgyChart, agyEscape)

	if got, err := secgate.ReadAgyBrain(agyRoot, conv, agyChart); err != nil || got != "<h1>perf</h1>" {
		t.Fatalf("ReadAgyBrain(valid) = %q, %v", got, err)
	}
	if _, err := secgate.ReadAgyBrain(agyRoot, conv, otherAgyChart); err == nil {
		t.Error("ReadAgyBrain allowed cross-conversation file")
	}
	if _, err := secgate.ReadAgyBrain(agyRoot, conv, agyEscape); err == nil {
		t.Error("ReadAgyBrain allowed symlink escape")
	}
}

// A home reached through a symlink ("/home/me" -> "/data/home/me") still serves a marker whose path is the
// physical one Codex recorded.
func TestReadCodexThroughALinkedHome(t *testing.T) {
	const thread = "01a20000-0000-7000-8000-000000000001"
	physical, home := t.TempDir(), filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(physical, home); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(physical, ".codex", "visualizations", "2026", "11", "01", thread)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	chart := filepath.Join(dir, "chart.html")
	if err := os.WriteFile(chart, []byte("<div>hi</div>"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := secgate.ReadCodex(filepath.Join(home, ".codex"), thread, "", chart, nil)
	if err != nil || got != "<div>hi</div>" {
		t.Fatalf("html = %q, %v", got, err)
	}
	if _, err := secgate.ReadCodex(filepath.Join(home, ".codex"), "01a20000-0000-7000-8000-000000000002", "", chart, nil); err == nil {
		t.Fatal("another session read it")
	}
}
