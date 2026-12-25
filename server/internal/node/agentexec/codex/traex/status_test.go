package traex

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTraexScreenStatus(t *testing.T) {
	rule := strings.Repeat("─", 76)
	markdownReply := "◆ Audit summary:\n\n" +
		"1. Validate configuration defaults\n" +
		"   > Loaded default retry settings from config.yaml.\n" +
		"   >\n" +
		"1. Check backward compatibility\n" +
		"   > 1. Legacy v1 route stays disabled by default\n" +
		"   > 2. Existing v2 clients continue without changes\n\n" +
		"2. Run test suite\n" +
		"   > All 42 unit tests passed.\n\n" +
		"3. Rollout plan\n" +
		"   > Keep staged canary enabled before full rollout.\n"

	negatives := map[string]string{
		"numbered list above short rule": "◆ Build and vet passed.\n\n1. First step\n2. Second step\n─────\n❯ Run /review on my current changes\n",
		"markdown numbered sections and blockquotes with plain Worked for": markdownReply + "\n" +
			"  Worked for 18s • 3:37 PM\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"markdown numbered sections and blockquotes with Worked for rule": markdownReply + "\n" +
			"── Worked for 18s " + strings.Repeat("─", 58) + "\n\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"user numbered prompt in scrollback above idle composer": "❯ 1. Summarize recent commits and list risks\n\n" +
			markdownReply + "\n  Worked for 12s • 3:37 PM\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"numbered draft inside idle composer": markdownReply + "\n" + rule + "\n" +
			"❯ 1. Draft follow-up item\n" +
			"  model · ~/demo · Context 12% left\n",
		"mid-stream markdown blockquote numbered items": markdownReply,
	}
	for name, scr := range negatives {
		t.Run("negative/"+name, func(t *testing.T) {
			if got := ScreenStatus(scr); got != proto.StatusDone {
				t.Fatalf("ScreenStatus(%s) = %q, want %q", name, got, proto.StatusDone)
			}
		})
	}

	positives := map[string]string{
		"codex-style command approval": "Would you like to run the following command?\n\n  $ go test ./...\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n",
		"traex command approval under markdown reply": markdownReply + "\n" +
			"  Would you like to run the following command?\n\n  $ go test ./...\n\n" +
			"❯ 1. Yes, proceed (y)\n  2. No, and tell TRAE CLI what to do differently (esc)\n\n" +
			"  Press enter to confirm or esc to cancel\n",
		"folder access prompt": "  Folder access\n  /path/to/workspace\n\n" +
			"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt\n" +
			"  injection. Trusting the directory allows project-local config, hooks, and exec policies to load.\n\n" +
			"❯ 1. Yes, continue\n  2. No, quit\n\n  enter continue  |  esc quit\n",
		"folder access cursor on second option": "  Folder access\n  /path/to/workspace\n\n" +
			"  Do you trust the contents of this directory?\n\n" +
			"  1. Yes, continue\n❯ 2. No, quit\n\n  enter continue  |  esc quit\n",
		"multi-select menu": "  Select checks to run\n\n❯ [ ] 1. Unit tests\n  [x] 2. Lint checks\n\n  Enter to select · Esc to cancel\n",
		"question overlay with esc hint": "  Question 1/2 (2 unanswered)\n  Which target environment should we use?\n\n" +
			"  › 1. Staging   isolated validation\n    2. Prod      live rollout\n\n" +
			"  tab to add notes | enter to submit answer | esc to interrupt\n",
		"enter to continue notice": rule + "\n  Configuration notice\n\n  Enter to continue · Esc to cancel\n",
		"arrow-key trust dialog":   "  Accessing workspace:\n  /path/to/workspace\n\n  > Yes, I trust this folder\n    No, exit\n\n  ↑/↓ Navigate · enter Confirm\n",
	}
	for name, scr := range positives {
		t.Run("positive/"+name, func(t *testing.T) {
			if got := ScreenStatus(scr); got != proto.StatusBlocked {
				t.Fatalf("ScreenStatus(%s) = %q, want %q:\n%s", name, got, proto.StatusBlocked, scr)
			}
		})
	}
}

func TestPaneOfPIDEnv(t *testing.T) {
	re := PaneEnvRe("HERDR_PANE_ID")
	env := []byte("PATH=/bin\x00HERDR_ENV=1\x00HERDR_PANE_ID=w79:p2\x00HERDR_TAB_ID=w79:t2\x00")
	if m := re.FindSubmatch(env); m == nil || string(m[1]) != "w79:p2" {
		t.Fatalf("linux environ: %q", m)
	}
	ps := []byte("traex HOME=/Users/x HERDR_PANE_ID=w2:p1 TERM=xterm\n")
	if m := re.FindSubmatch(ps); m == nil || string(m[1]) != "w2:p1" {
		t.Fatalf("ps -E: %q", m)
	}
	if m := re.FindSubmatch([]byte("XHERDR_PANE_ID=w9:p9\x00")); m != nil {
		t.Fatalf("prefix-colliding env matched: %q", m)
	}
	if PaneEnvRe("HERDR_PANE_ID") != re {
		t.Fatal("PaneEnvRe did not return cached regexp")
	}
}

func TestTitleWorking(t *testing.T) {
	if !TitleWorking("⠸ running") || !TitleWorking("  ⠋ busy") {
		t.Fatal("braille spinner title was not detected as working")
	}
	if TitleWorking("plain title") || TitleWorking("") {
		t.Fatal("non-spinner title was misclassified as working")
	}
}

func TestTraexNativeAndAppliedStatus(t *testing.T) {
	// Synthetic custom:persona idle report still falls back to title/screen status.
	if got := nativeStatus(host.Agent{
		PaneID:       "w1:p3",
		AgentStatus:  proto.StatusIdle,
		AgentSession: &host.AgentSession{Source: resumeSource, Agent: agent, Kind: "id", Value: testThreadMain},
	}, resumeSource); got != "" {
		t.Fatalf("synthetic custom:persona idle should fall back, got %q", got)
	}
	// Native herdr-core idle is preserved.
	if got := nativeStatus(host.Agent{PaneID: "herdr-core:t3", AgentStatus: proto.StatusIdle}, resumeSource); got != proto.StatusIdle {
		t.Fatalf("native herdr-core idle = %q, want %q", got, proto.StatusIdle)
	}
	// Distinct native reporter Idle is preserved on foreground source, while synthetic custom:persona falls back.
	nativeHerdr := host.Agent{
		PaneID:       "w1:p4",
		AgentStatus:  proto.StatusIdle,
		AgentSession: &host.AgentSession{Source: "herdr:trae", Agent: agent, Kind: "id", Value: testThreadMain},
	}
	if got := appliedStatus(nativeHerdr, foregroundSource, foregroundSource, resumeSource); got != proto.StatusIdle {
		t.Fatalf("native foreground idle = %q, want %q", got, proto.StatusIdle)
	}
	syntheticHerdr := host.Agent{
		PaneID:       "w1:p4",
		AgentStatus:  proto.StatusIdle,
		AgentSession: &host.AgentSession{Source: resumeSource, Agent: agent, Kind: "id", Value: testThreadMain},
	}
	if got := appliedStatus(syntheticHerdr, foregroundSource, foregroundSource, resumeSource); got != "" {
		t.Fatalf("synthetic foreground idle should fall back, got %q", got)
	}
}

func TestTraexPaneOwnersProcessAncestry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		parents   map[int]int
		preferred string
		want      string
	}{
		{name: "nested writer has smaller pid", parents: map[int]int{10: 30, 30: 90, 90: 1}, want: testThreadMain},
		{name: "nested host is superseded", parents: map[int]int{10: 30, 30: 90, 90: 1}, preferred: testThreadNew, want: testThreadMain},
		{name: "independent host wins", parents: map[int]int{10: 1, 90: 1}, preferred: testThreadMain, want: testThreadMain},
		{name: "independent roots are stable", parents: map[int]int{10: 1, 90: 1}, want: testThreadNew},
		{name: "unknown ancestry preserves owned host", preferred: testThreadMain, want: testThreadMain},
		{name: "unknown ancestry is not guessed"},
		{name: "cyclic ancestry is not guessed", parents: map[int]int{10: 90, 90: 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owners := map[int][]string{90: {testThreadMain}, 10: {testThreadNew}}
			parent := func(pid int) (int, error) {
				if next, ok := tc.parents[pid]; ok {
					return next, nil
				}
				return 0, os.ErrPermission
			}
			for range 32 {
				if got := paneThread(owners, tc.preferred, parent); got != tc.want {
					t.Fatalf("terminal conversation = %q, want %q", got, tc.want)
				}
			}
		})
	}
}
