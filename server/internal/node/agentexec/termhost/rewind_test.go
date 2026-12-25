package termhost

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRewindDeps struct {
	plainScreen bool
	path        string
	looked      string
	ansi        string
	recent      string
	prompt      RewindPrompt
	hasPrompt   bool
	ansiReads   int
	appliedID   string
	appliedUUID string
}

func (d *fakeRewindDeps) PlainScreen(string) bool      { return d.plainScreen }
func (d *fakeRewindDeps) TranscriptPath(string) string { return d.path }
func (d *fakeRewindDeps) MarkLooked(key string) bool {
	seen := d.looked == key
	d.looked = key
	return seen
}
func (d *fakeRewindDeps) ReadPaneANSI(context.Context, string, int) (string, error) {
	d.ansiReads++
	return d.ansi, nil
}
func (d *fakeRewindDeps) ReadPaneRecent(context.Context, string, int) (string, error) {
	return d.recent, nil
}
func (d *fakeRewindDeps) LastPrompt(string) (RewindPrompt, bool) { return d.prompt, d.hasPrompt }
func (d *fakeRewindDeps) ApplyRewind(id, uuid string) {
	d.appliedID, d.appliedUUID = id, uuid
}

func claudeBoxScreen(above, box string, grey bool) string {
	rule := strings.Repeat("─", 40)
	text := "\x1b[38;5;15m" + box + "\x1b[0m"
	if grey {
		text = "\x1b[2m" + box + "\x1b[0m"
	}
	return above + "\n" + rule + "\n❯ " + text + "\n" + rule + "\n"
}

func TestRewindScreenKeyChangesWithScreenOrTranscriptSize(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k1 := RewindScreenKey("screen-a", p)
	k2 := RewindScreenKey("screen-a", p)
	if k1 != k2 || !strings.HasSuffix(k1, "/4") {
		t.Fatalf("keys = %q / %q", k1, k2)
	}
	if err := os.WriteFile(p, []byte("abc\nmore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if k3 := RewindScreenKey("screen-a", p); k3 == k1 || !strings.HasSuffix(k3, "/9") {
		t.Fatalf("transcript growth did not change key: %q -> %q", k1, k3)
	}
	if k4 := RewindScreenKey("screen-b", p); k4 == k1 {
		t.Fatalf("screen change did not change key: %q", k4)
	}
}

func TestDetectTerminalRewind(t *testing.T) {
	rule := strings.Repeat("─", 40)
	rewoundPlain := "❯ 一\n● 答一\n" + rule + "\n❯ 按这个做\n" + rule + "\n"
	rewoundANSI := claudeBoxScreen("❯ 一\n● 答一", "按这个做", false)

	t.Run("detects rewind and applies once on still screen", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		_ = os.WriteFile(p, []byte("line1\n"), 0o600)
		d := &fakeRewindDeps{
			path:      p,
			ansi:      rewoundANSI,
			recent:    rewoundPlain,
			prompt:    NewRewindPrompt("u2", "按这个做", "一", false),
			hasPrompt: true,
		}
		DetectTerminalRewind(d, "s1", "w1:p1", rewoundPlain)
		if d.appliedID != "s1" || d.appliedUUID != "u2" || d.ansiReads != 1 {
			t.Fatalf("applied=(%q,%q) ansiReads=%d", d.appliedID, d.appliedUUID, d.ansiReads)
		}
		// Calling again with identical screen + transcript size must not re-read ANSI.
		d.appliedID, d.appliedUUID = "", ""
		DetectTerminalRewind(d, "s1", "w1:p1", rewoundPlain)
		if d.ansiReads != 1 || d.appliedUUID != "" {
			t.Fatalf("still screen re-read ANSI: reads=%d applied=%q", d.ansiReads, d.appliedUUID)
		}
	})

	t.Run("skips plain screen host without ANSI read", func(t *testing.T) {
		d := &fakeRewindDeps{plainScreen: true, ansi: rewoundANSI, recent: rewoundPlain, prompt: NewRewindPrompt("u2", "按这个做", "一", false), hasPrompt: true}
		DetectTerminalRewind(d, "s1", "w1:p1", rewoundPlain)
		if d.ansiReads != 0 || d.appliedUUID != "" {
			t.Fatalf("plain screen read ANSI=%d applied=%q", d.ansiReads, d.appliedUUID)
		}
	})

	t.Run("grey suggestion is not treated as draft and read once", func(t *testing.T) {
		d := &fakeRewindDeps{
			ansi:      claudeBoxScreen("❯ 一\n● 答一", "按这个做", true),
			recent:    rewoundPlain,
			prompt:    NewRewindPrompt("u2", "按这个做", "一", false),
			hasPrompt: true,
		}
		DetectTerminalRewind(d, "s1", "w1:p1", rewoundPlain)
		DetectTerminalRewind(d, "s1", "w1:p1", rewoundPlain)
		if d.ansiReads != 1 || d.appliedUUID != "" {
			t.Fatalf("grey suggestion: ansiReads=%d applied=%q", d.ansiReads, d.appliedUUID)
		}
	})

	t.Run("typed again lookalike is rejected", func(t *testing.T) {
		typedAgainPlain := "❯ 一\n● 答一\n❯ 按这个做\n● API Error\n" + rule + "\n❯ 按这个做\n" + rule + "\n"
		d := &fakeRewindDeps{
			ansi:      claudeBoxScreen("❯ 一\n● 答一\n❯ 按这个做\n● API Error", "按这个做", false),
			recent:    typedAgainPlain,
			prompt:    NewRewindPrompt("u2", "按这个做", "一", false),
			hasPrompt: true,
		}
		DetectTerminalRewind(d, "s1", "w1:p1", typedAgainPlain)
		if d.appliedUUID != "" {
			t.Fatalf("typed-again lookalike applied rewind %q", d.appliedUUID)
		}
	})

	t.Run("unanswered prompt has no LastPrompt", func(t *testing.T) {
		d := &fakeRewindDeps{ansi: rewoundANSI, recent: rewoundPlain, hasPrompt: false}
		DetectTerminalRewind(d, "s1", "w1:p1", rewoundPlain)
		if d.appliedUUID != "" {
			t.Fatalf("unanswered prompt applied rewind %q", d.appliedUUID)
		}
	})
}
