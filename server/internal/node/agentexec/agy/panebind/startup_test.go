package panebind

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyTestRule         = "────────────────────────────────────────"
	agyStatusLineScreen = agyTestRule + "\n>\n" + agyTestRule + "\nExample model │ Ctx 12%\n"
	agyWelcomeScreen    = " Welcome to Antigravity CLI\n\n Choose your color scheme\n > Dark\n   Light\n\n ↑/↓ Navigate · enter Confirm\n"
)

const agyTrustScreen = "Accessing workspace:\n\n/work/example-project\n\nDo you trust the contents of this project?\n\n" +
	"Antigravity CLI requires permission to read, edit, and execute files here.\n\n> Yes, I trust this folder\n  No, exit\n\n" +
	"  ↑/↓ Navigate · enter Confirm\n                                                   auto · Example model · medium\n"

const agyIdleScreen = " Antigravity CLI\n╭──────────────────────────────────────╮\n│ >                                    │\n╰──────────────────────────────────────╯\n ? for shortcuts\n"

func TestAgyColorPickerWithNativePreview(t *testing.T) {
	text := "Welcome to Antigravity CLI\nChoose your color scheme:\n" +
		"> terminal (current)     ╭───────────────╮\n" +
		"  light                  │ > you: sample │\n" +
		"  solarized dark         │ example       │\n" +
		"  colorblind-friendly dark ╰─────────────╯\nKeyboard: ↑/↓ Navigate  enter Save  esc Cancel"
	if !colorPicker(text) {
		t.Fatal("the preview column hid the native theme selection")
	}
	if colorPicker(text+"\nAccept the terms?") || colorPicker(strings.Replace(text, "> terminal (current)", "> Sign in", 1)) {
		t.Fatal("a non-color selection received Enter")
	}
}

// trustKeys picks "Yes, I trust this folder" wherever the cursor is, and answers no other dialog.
func TestAgyTrustKeys(t *testing.T) {
	moved := strings.Replace(strings.Replace(agyTrustScreen, "> Yes", "  Yes", 1), "  No, exit", "> No, exit", 1)
	other := strings.Replace(agyTrustScreen, "Do you trust the contents of this project?", "Run this command?", 1)
	for name, tc := range map[string]struct {
		screen string
		want   []string
	}{
		"cursor on yes":  {agyTrustScreen, []string{"enter"}},
		"cursor on no":   {moved, []string{"up", "enter"}},
		"another dialog": {other, nil},
		"input box":      {agyIdleScreen, nil},
	} {
		if got := trustKeys(tc.screen); !slices.Equal(got, tc.want) {
			t.Errorf("%s: keys %v, want %v", name, got, tc.want)
		}
	}
}

const agyEligibilityWarning = "⚠ Eligibility Check\n  ⎿  Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently\n     available in your location.\n"

func TestAgyEligibilityPreemptsInput(t *testing.T) {
	for _, text := range []string{
		"> Explain this Eligibility check failed: message\n",
		"> " + agyEligibilityWarning,
		"> Explain this message\n  " + agyEligibilityWarning,
		agyEligibilityWarning + ". /tmp/agent-start-123.sh\n",
		agyEligibilityWarning + agyIdleScreen,
		agyEligibilityWarning + "> a later turn\n",
		"⚠ Eligibility Check\n  ⎿  Checking…\n",
	} {
		if EligibilityFailed(text) {
			t.Fatalf("mistook a quote or stale failure for a refusal: %q", text)
		}
	}

	for _, text := range []string{
		agyEligibilityWarning,
		strings.Replace(agyEligibilityWarning, "⚠", "⚠️", 1),
		"> message\n" + agyEligibilityWarning + "────────\n>\n────────\n? for shortcuts",
		agyEligibilityWarning + "────────\n> Auto mode\n────────\n? for shortcuts",
	} {
		if !EligibilityFailed(text) {
			t.Errorf("missed refusal: %q", text)
		}
	}
}

func TestAgyTrustFolderScreenReadiness(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		wantReads   int
	}{
		{"default footer", agyIdleScreen, 1},
		{"custom status line", agyStatusLineScreen, 1},
		{"custom status line with placeholder", agyTestRule + "\n> Auto mode (shift+tab to cycle)\n" + agyTestRule + "\nExample status\n", 1},
		{"empty status line", agyTestRule + "\n  >   \n" + agyTestRule + "  \n\n", 1},
		{"shell continuation", "~/work/example-project $ agy\n>\n", 2},
		{"shell command mentions hint", "$ echo '? for shortcuts'\n", 2},
		{"loading banner with rules", agyTestRule + "\nLoading Antigravity CLI…\n" + agyTestRule + "\n", 2},
		{"incomplete input box", agyTestRule + "\n>\n", 2},
		{"old input box above shell", agyStatusLineScreen + "$ agy\nLoading…\n", 2},
		{"dialog over ready input", agyTestRule + "\n>\n" + agyTestRule + "\nEnter to confirm · Esc to cancel\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := []string{tc.frame, agyIdleScreen}
			var reads int
			var sent [][]string
			p := TrustPorts{
				Agent:        "agy",
				TrustWait:    5 * time.Second,
				InitWait:     5 * time.Second,
				TrustPoll:    time.Millisecond,
				WelcomeGrace: 5 * time.Second,
				ReadPane: func(context.Context, string) (string, error) {
					idx := reads
					if idx >= len(frames) {
						idx = len(frames) - 1
					}
					reads++
					return frames[idx], nil
				},
				SendKeys: func(_ context.Context, _ string, keys ...string) error {
					sent = append(sent, slices.Clone(keys))
					return nil
				},
				PaneStatus: func(context.Context, string) (string, string, bool) {
					return "agy", proto.StatusIdle, true
				},
			}
			if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); err != nil {
				t.Fatal(err)
			}
			if reads != tc.wantReads {
				t.Errorf("read the pane %d times, want %d", reads, tc.wantReads)
			}
			if len(sent) != 0 {
				t.Errorf("unexpected keys: %v", sent)
			}
		})
	}
}

func TestAgyClearOverlayWaitsForCustomStatusLine(t *testing.T) {
	frames := []string{agyTrustScreen, "Loading Antigravity CLI…\n", agyStatusLineScreen, agyIdleScreen}
	var reads int
	var events []string
	var sent [][]string
	p := TrustPorts{
		Agent:     "agy",
		TrustWait: 5 * time.Second,
		TrustPoll: time.Millisecond,
		ReadPane: func(context.Context, string) (string, error) {
			events = append(events, "read")
			idx := reads
			if idx >= len(frames) {
				idx = len(frames) - 1
			}
			reads++
			return frames[idx], nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			events = append(events, "keys:"+strings.Join(keys, ","))
			sent = append(sent, slices.Clone(keys))
			return nil
		},
	}
	if err := ClearOverlay(t.Context(), "w1:p2", agyTrustScreen, p); err != nil {
		t.Fatal(err)
	}
	if reads != 3 {
		t.Errorf("read the pane %d times, want one read per frame through the custom status line", reads)
	}
	if len(events) == 0 || events[0] != "keys:enter" || len(sent) != 1 {
		t.Fatalf("want one Enter before reading the pane, got events=%v sent=%v", events, sent)
	}
}

func TestAgyPartialWelcomeCanFinishAfterTheColorGrace(t *testing.T) {
	frame := "Welcome to Antigravity CLI\nChoose your color scheme:"
	frames := []string{frame, frame, agyIdleScreen}
	var reads int
	var sent [][]string
	p := TrustPorts{
		Agent:        "agy",
		TrustWait:    time.Second,
		InitWait:     time.Second,
		TrustPoll:    2 * time.Millisecond,
		WelcomeGrace: time.Millisecond,
		ReadPane: func(context.Context, string) (string, error) {
			idx := reads
			if idx >= len(frames) {
				idx = len(frames) - 1
			}
			reads++
			return frames[idx], nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			sent = append(sent, slices.Clone(keys))
			return nil
		},
		PaneStatus: func(context.Context, string) (string, string, bool) {
			return "agy", proto.StatusIdle, true
		},
	}
	if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); err != nil || len(sent) != 0 {
		t.Fatalf("slow welcome received keys or failed the start: %v, %v", err, sent)
	}
}

func TestAgyColorPickerThatChangesBeforeConfirmationReceivesNoKey(t *testing.T) {
	var sent [][]string
	p := TrustPorts{
		WelcomeGrace: 5 * time.Second,
		ReadPane:     func(context.Context, string) (string, error) { return agyIdleScreen, nil },
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			sent = append(sent, slices.Clone(keys))
			return nil
		},
	}
	watch := &WelcomeWatch{since: time.Now().Add(-p.WelcomeGrace)}
	if err := CheckStartup(t.Context(), "w1:p2", agyWelcomeScreen, watch, p); err != nil {
		t.Fatal(err)
	}
	if watch.confirmed || len(sent) != 0 {
		t.Fatal("sent a key to the screen that replaced the picker")
	}
}

func TestAgySetupLeavesOwnerDecisionsUntouched(t *testing.T) {
	for _, frame := range []string{
		strings.Replace(agyWelcomeScreen, "> Dark", "> Allow", 1),
		strings.Replace(agyWelcomeScreen, "Choose your color scheme", "Choose your color scheme\nAccept the terms?", 1),
		"Welcome to the Antigravity CLI. You are currently not signed in.\n > Sign in\n   Exit\n ↑/↓ Navigate · enter Select",
	} {
		var sent [][]string
		p := TrustPorts{
			Agent:        "agy",
			TrustWait:    40 * time.Millisecond,
			InitWait:     40 * time.Millisecond,
			TrustPoll:    2 * time.Millisecond,
			WelcomeGrace: time.Millisecond,
			ReadPane:     func(context.Context, string) (string, error) { return frame, nil },
			SendKeys: func(_ context.Context, _ string, keys ...string) error {
				sent = append(sent, slices.Clone(keys))
				return nil
			},
		}
		err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p)
		if err != ErrSetup || len(sent) != 0 {
			t.Fatalf("owner setup received keys or was accepted: %v, keys %v", err, sent)
		}
	}
}

func TestTrustFolderDialogNoticeInitAndWelcomeWhiteBox(t *testing.T) {
	const noticeScreen = " Antigravity CLI\n ┃ Auto is now the default agent mode\n ┃ esc to dismiss\n" + agyStatusLineScreen

	t.Run("welcome_grace_for_defaults_and_bounds", func(t *testing.T) {
		if got := WelcomeGraceFor(DefaultTrustWait); got != DefaultWelcomeGrace {
			t.Fatalf("WelcomeGraceFor(default) = %s, want %s", got, DefaultWelcomeGrace)
		}
		if got := WelcomeGraceFor(300 * time.Millisecond); got != 100*time.Millisecond {
			t.Fatalf("WelcomeGraceFor(300ms) = %s, want 100ms", got)
		}
		if got := WelcomeGraceFor(0); got != DefaultWelcomeGrace {
			t.Fatalf("WelcomeGraceFor(0) = %s, want %s", got, DefaultWelcomeGrace)
		}
	})

	t.Run("trust_dialog_answered_once_and_persistent_dialog_bounded", func(t *testing.T) {
		screen := agyTrustScreen
		var sent [][]string
		p := TrustPorts{
			Agent:        "agy",
			TrustWait:    5 * time.Second,
			InitWait:     time.Second,
			TrustPoll:    time.Millisecond,
			WelcomeGrace: DefaultWelcomeGrace,
			ReadPane:     func(context.Context, string) (string, error) { return screen, nil },
			SendKeys: func(_ context.Context, _ string, keys ...string) error {
				sent = append(sent, slices.Clone(keys))
				screen = agyStatusLineScreen
				return nil
			},
			PaneStatus: func(context.Context, string) (string, string, bool) { return "agy", proto.StatusIdle, true },
		}
		if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); err != nil {
			t.Fatalf("TrustFolder: %v", err)
		}
		if len(sent) != 1 || !slices.Equal(sent[0], []string{"enter"}) {
			t.Fatalf("sent = %v, want single enter", sent)
		}

		// Persistent identical dialog is answered once and returns after TrustWait.
		sent = nil
		p.TrustWait = 25 * time.Millisecond
		p.ReadPane = func(context.Context, string) (string, error) { return agyTrustScreen, nil }
		p.SendKeys = func(_ context.Context, _ string, keys ...string) error {
			sent = append(sent, slices.Clone(keys))
			return nil
		}
		if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); err != nil {
			t.Fatalf("persistent dialog returned error: %v", err)
		}
		if len(sent) != 1 {
			t.Fatalf("persistent identical dialog answered %d times, want 1", len(sent))
		}
	})

	t.Run("notice_dismissed_and_unknown_status_bounded_by_init_wait", func(t *testing.T) {
		screen := noticeScreen
		var sent [][]string
		p := TrustPorts{
			Agent:        "agy",
			TrustWait:    5 * time.Second,
			InitWait:     25 * time.Millisecond,
			TrustPoll:    time.Millisecond,
			WelcomeGrace: DefaultWelcomeGrace,
			ReadPane:     func(context.Context, string) (string, error) { return screen, nil },
			SendKeys: func(_ context.Context, _ string, keys ...string) error {
				sent = append(sent, slices.Clone(keys))
				if slices.Contains(keys, "escape") {
					screen = agyStatusLineScreen
				}
				return nil
			},
			PaneStatus: func(context.Context, string) (string, string, bool) { return "agy", proto.StatusUnknown, true },
		}
		began := time.Now()
		if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); err != nil {
			t.Fatalf("TrustFolder: %v", err)
		}
		if took := time.Since(began); took > time.Second {
			t.Fatalf("unknown status wait took %s, expected bounded by InitWait", took)
		}
		if len(sent) != 1 || !slices.Equal(sent[0], []string{"escape"}) {
			t.Fatalf("sent = %v, want single escape", sent)
		}
	})

	t.Run("welcome_watch_explicit_grace_and_startup_errors", func(t *testing.T) {
		var sent [][]string
		p := TrustPorts{
			Agent:        "agy",
			TrustWait:    2 * time.Second,
			InitWait:     time.Second,
			TrustPoll:    2 * time.Millisecond,
			WelcomeGrace: DefaultWelcomeGrace,
			ReadPane:     func(context.Context, string) (string, error) { return agyWelcomeScreen, nil },
			SendKeys: func(_ context.Context, _ string, keys ...string) error {
				sent = append(sent, slices.Clone(keys))
				return nil
			},
		}
		err := TrustFolder(t.Context(), "w1:p2", NewWelcomeWatchWithGrace(15*time.Millisecond), p)
		if !errors.Is(err, ErrSetup) || len(sent) != 1 || !slices.Equal(sent[0], []string{"enter"}) {
			t.Fatalf("persistent color picker after explicit grace: err=%v sent=%v", err, sent)
		}

		// StartupError and custom EligibilityErr preempt readiness immediately.
		customElig := errors.New("custom eligibility refusal")
		p.ReadPane = func(context.Context, string) (string, error) { return agyEligibilityWarning + agyStatusLineScreen, nil }
		p.EligibilityErr = func(context.Context) error { return customElig }
		if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); !errors.Is(err, customElig) {
			t.Fatalf("eligibility err = %v, want %v", err, customElig)
		}
		p.ReadPane = func(context.Context, string) (string, error) {
			return "CLI error: invalid model\n" + agyIdleScreen, nil
		}
		p.StartupError = func(text string) string {
			if strings.Contains(text, "CLI error:") {
				return "CLI error: invalid model"
			}
			return ""
		}
		if err := TrustFolder(t.Context(), "w1:p2", &WelcomeWatch{}, p); err == nil || err.Error() != "CLI error: invalid model" {
			t.Fatalf("startup error = %v, want CLI error", err)
		}
	})
}
