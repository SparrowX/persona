package termhost

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The last lines a fresh shell's startup files leave on screen while they wait for a key, and prompts that do not.
func TestShellQuestion(t *testing.T) {
	for _, tc := range []struct {
		screen string
		asks   bool
	}{
		{"Last login: Mon Nov  9 22:01:13 on ttys004\n[oh-my-zsh] Would you like to update? [Y/n] ", true},
		{"Proceed with the upgrade? [y/N]: ", true},
		{"Continue (y/n)?", true},
		{"Overwrite the existing file? (yes/no) ", true},
		{"Press Enter to continue", true},
		{"press any key to go on…", true},
		// #10365: the questions no environment variable turns off, which read single keys
		{"zsh compinit: insecure directories, run compaudit for list.\nIgnore insecure directories and continue [y] or abort compinit [n]? ", true},
		{"ED25519 key fingerprint is SHA256:abc.\nAre you sure you want to continue connecting (yes/no/[fingerprint])? ", true},
		{"(0)  Exit, creating the file ~/.zshrc containing just a comment.\n\n--- Type one of the keys in parentheses --- ", true},
		{"[Oh My Bash] Would you like to check for updates? [Y/n]: ", true},
		{"  Does this look like a diamond (rotated square)?\n\n(q)  Quit and do nothing.\n\nChoice [ynq]: ", true},
		{"Enter passphrase for key '/home/me/.ssh/id_ed25519': ", true},
		{"[sudo] password for me: ", true},
		{"Password: ", true},
		{"Do you wish to trust '/p/.rvmrc'? y[es], n[o], v[iew], c[ancel]> ", true},
		{"[main] $ ", false},
		{"me@host ~/password-tools % ", false},
		{"choice of words: ", false},
		{"$ ", false},
		{"user@host:~/proj$ ", false},
		{"➜  proj git:(main) ", false},
		{"~/proj on main\n❯ ", false},
		{"user@host ~/proj> ", false},
		{"[oh-my-zsh] Would you like to update? [Y/n] n\n➜  proj ", false}, // answered: a prompt below it
		{"", false},
	} {
		if got := ShellQuestion(tc.screen) != ""; got != tc.asks {
			t.Errorf("%q: asks %v, want %v", tc.screen, got, tc.asks)
		}
	}
}

// What the app offers for each startup question (start.continue): the answers, whether it reads a line, one key (no
// Enter after it, even echoed) or a secret, and what Enter alone answers. A secret prompt gets Ctrl-C alone and ssh's
// host key never a "yes".
func TestShellQuestionChoices(t *testing.T) {
	for _, tc := range []struct {
		line, kind, choices         string
		lineMode, singleKey, secret bool
		def                         string
	}{
		{"[oh-my-zsh] Would you like to update? [Y/n]", "update", "y,n,enter", false, true, false, "y"},
		{"[Oh My Bash] Would you like to check for updates? [Y/n]:", "update", "y,n,enter", true, false, false, "y"},
		{"Proceed with the upgrade? [y/N]:", "yes_no", "y,n,enter", true, false, false, "n"},
		{"Continue (y/n)?", "yes_no", "y,n,enter", false, false, false, ""},
		{"Overwrite the existing file? (yes/no)", "yes_no", "yes,no", true, false, false, ""},
		{"Press Enter to continue", "press_key", "enter", false, false, false, ""},
		{"Ignore insecure directories and continue [y] or abort compinit [n]?", "compinit", "y,n", false, true, false, ""},
		{"Are you sure you want to continue connecting (yes/no/[fingerprint])?", "ssh_host_key", "no,cancel", true, false, false, ""},
		{"--- Type one of the keys in parentheses ---", "zsh_newuser", "q,0", false, true, false, ""},
		{"Choice [ynq]:", "p10k_wizard", "q", false, true, false, ""},
		{"Do you wish to trust '/p/.rvmrc'? y[es], n[o], v[iew], c[ancel]>", "rvm_trust", "n,c", true, false, false, ""},
		{"Enter passphrase for key '/home/me/.ssh/id_ed25519':", "secret", "cancel", true, false, true, ""},
		{"[sudo] password for me:", "secret", "cancel", true, false, true, ""},
	} {
		if ShellQuestion(tc.line) != tc.line {
			t.Errorf("%q is not a question", tc.line)
		}
		ask := QuestionChoices(tc.line)
		data := ask.Args()
		if ask.Kind() != tc.kind || data["choices"] != tc.choices || ask.LineMode() != tc.lineMode || ask.SingleKey() != tc.singleKey ||
			ask.Secret() != tc.secret || ask.Default() != tc.def {
			t.Errorf("%q: %+v (%v)", tc.line, ask, data)
		}
		for _, c := range ask.Choices() {
			for _, k := range c.Keys() {
				if len([]rune(k)) != 1 && k != "enter" && k != "ctrl+c" {
					t.Errorf("%q: %s presses %q", tc.line, c.ID(), k)
				}
			}
		}
	}
	if c, ok := QuestionChoices("Enter passphrase for key 'k':").Choice("cancel"); !ok || len(c.Keys()) != 1 || c.Keys()[0] != "ctrl+c" {
		t.Errorf("a secret prompt's cancel: %+v", c)
	}
	if _, ok := QuestionChoices("Are you sure you want to continue connecting (yes/no/[fingerprint])?").Choice("yes"); ok {
		t.Error("trusting a host key is offered from the app")
	}
}

func TestOfferedAnswer(t *testing.T) {
	ask, choice, ok := OfferedAnswer("Enter passphrase for key 'k':", "cancel")
	if !ok || !ask.Secret() || choice.ID() != "cancel" {
		t.Fatalf("cancel on secret: ask=%+v choice=%+v ok=%v", ask, choice, ok)
	}
	if _, _, ok := OfferedAnswer("Enter passphrase for key 'k':", "enter"); ok {
		t.Fatal("secret prompt accepted non-cancel choice")
	}
	if _, _, ok := OfferedAnswer("Are you sure you want to continue connecting (yes/no/[fingerprint])?", "yes"); ok {
		t.Fatal("ssh host key accepted yes")
	}
}

type fakeSettleDeps struct {
	mu      sync.Mutex
	visible string
	recent  string
	readErr error
	noScr   bool
	front   bool
}

func (d *fakeSettleDeps) ReadPane(_ context.Context, _, source string, _ int) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if source == "recent-unwrapped" {
		return d.recent, nil
	}
	return d.visible, d.readErr
}

func (d *fakeSettleDeps) IsNoScreen(err error) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return err != nil && d.noScr
}

func (d *fakeSettleDeps) ShellBackOrUnknown(context.Context, string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.front
}

func TestSettleShellStateMachine(t *testing.T) {
	t.Run("quiet prompt settles before deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := &fakeSettleDeps{visible: "PS C:\\work> ", front: true}
			started := time.Now()
			q, _, waiting, err := SettleShell(context.Background(), d, "p1", 5*time.Second, 300*time.Millisecond, 2*time.Second, 50*time.Millisecond)
			if err != nil || waiting || q != "" {
				t.Fatalf("got q=%q waiting=%v err=%v", q, waiting, err)
			}
			elapsed := time.Since(started)
			if elapsed < 300*time.Millisecond || elapsed >= 5*time.Second {
				t.Fatalf("settled after %v, want >=300ms and <5s", elapsed)
			}
		})
	})

	t.Run("non-shell foreground waits out settle limit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := &fakeSettleDeps{visible: "> ", front: false}
			started := time.Now()
			_, _, waiting, err := SettleShell(context.Background(), d, "p1", 600*time.Millisecond, 100*time.Millisecond, 2*time.Second, 50*time.Millisecond)
			if err != nil || waiting {
				t.Fatalf("got waiting=%v err=%v", waiting, err)
			}
			if elapsed := time.Since(started); elapsed < 600*time.Millisecond {
				t.Fatalf("settled after %v, want full settle wait 600ms", elapsed)
			}
		})
	})

	t.Run("startup question triggers waiting with recent screen", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := &fakeSettleDeps{
				visible: "[oh-my-zsh] Would you like to update? [Y/n] ",
				recent:  "Last login\n[oh-my-zsh] Would you like to update? [Y/n] ",
				front:   true,
			}
			q, full, waiting, err := SettleShell(context.Background(), d, "p1", 5*time.Second, 100*time.Millisecond, 200*time.Millisecond, 50*time.Millisecond)
			if err != nil || !waiting || q != "[oh-my-zsh] Would you like to update? [Y/n]" || full != d.recent {
				t.Fatalf("got q=%q full=%q waiting=%v err=%v", q, full, waiting, err)
			}
		})
	})

	t.Run("no-screen error retries until prompt appears", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := &fakeSettleDeps{readErr: errors.New("not drawn yet"), noScr: true, front: true}
			time.AfterFunc(120*time.Millisecond, func() {
				d.mu.Lock()
				d.readErr, d.visible = nil, "$ "
				d.mu.Unlock()
			})
			started := time.Now()
			_, _, waiting, err := SettleShell(context.Background(), d, "p1", 5*time.Second, 150*time.Millisecond, 2*time.Second, 50*time.Millisecond)
			if err != nil || waiting {
				t.Fatalf("got waiting=%v err=%v", waiting, err)
			}
			if elapsed := time.Since(started); elapsed < 250*time.Millisecond {
				t.Fatalf("returned too early after %v", elapsed)
			}
		})
	})
}
