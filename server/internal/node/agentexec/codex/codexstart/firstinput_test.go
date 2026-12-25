package codexstart_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	firstInputReady      = "│ model:     gpt-6 xhigh   /model to change │\n│ directory: /tmp/proj                     │\n╰──────────────────────────────────────────╯\n\n› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"
	firstInputUpdate0169 = "  Update available · 0.169.0 → 0.170.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  enter continue · esc skip\n"
)

// Migrated verbatim from node/codex_start_input_test.go (Refs #41307, W13-5F).
func TestCodexFirstPromptWithPasteChips(t *testing.T) {
	prompt := "context body\nmiddle line\nfinal tail"
	for _, tc := range []struct {
		draft string
		want  bool
	}{
		{prompt, true},
		{"[Pasted Content 35 chars]", true},
		{"[Pasted Content 13 chars]", false}, // the tail has not arrived yet
		{"[Pasted Content 13 chars]middle line\nfinal tail", true},
		{"[Pasted Content 11 chars]middle line\nfinal tail", false},
		{"[Pasted Content 13 chars]middle line[Pasted Content 1 chars]final tail", true},
		{"context body", false},
		{"[Pasted Content 0 chars]", false},
		{"[Pasted Content 999999999999999999999 chars]", false},
		{"[Pasted Content 500 chars]", false},
		{"[Pasted Content 13 chars]somebody else's draft", false},
		{"[Pasted Content 13 chars]final tail middle line", false},
		{"final tail[Pasted Content 13 chars]context body", false},
	} {
		if got := codexstart.FirstPromptShown(tc.draft, prompt); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.draft, got, tc.want)
		}
	}
	if !codexstart.FirstPromptShown("[Pasted Content 5 chars]m[Pasted Content 5 chars] #2tail", "abcdemfghijtail") {
		t.Fatal("equal-sized chips with Codex's disambiguation suffix were rejected")
	}
	if !codexstart.FirstPromptShown("[Pasted Content 4 chars]", "a\r\nb\r\n") {
		t.Fatal("paste counts must use Codex's normalized line endings")
	}
}

// Migrated from node/codex_start_input_test.go (Refs #41307, W13-5F).
func TestCodexFirstPasteAcrossBlankLine(t *testing.T) {
	cur := firstInputReady
	var sentKeys [][]string
	err := codexstart.FirstInput(context.Background(), "w1:p1", "First paragraph.\n\nSecond paragraph.", codexstart.FirstInputPorts{
		Ready:          func(context.Context, string) error { return nil },
		ReadVisible:    func(context.Context, string) (string, error) { return cur, nil },
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendText: func(context.Context, string, string) error {
			cur = "› First paragraph.\n\n  Second paragraph.\n\n  GPT-6.2-Sol default · /work/project\n" +
				"                            ⚠ 1 warning · f2 to view\n"
			return nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			sentKeys = append(sentKeys, slices.Clone(keys))
			return nil
		},
		Paste:             func(p string) string { return p },
		InertControls:     func(s string) string { return s },
		Screen:            func(context.Context, string) (screen.CodexScreen, error) { return screen.ReadCodex(cur), nil },
		Uncertain:         markUncertain,
		PromptUnconfirmed: func(view string) error { return fmt.Errorf("unconfirmed: %s", view) },
		Wait:              func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
		ConfirmTimeout:    time.Second,
		DialogPause:       time.Millisecond,
		Step:              time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{"enter"}) {
		t.Fatalf("first paste was not submitted once: %v", sentKeys)
	}
}

// Migrated from node/codex_start_input_test.go (Refs #41307, W13-5F).
func TestCodexFirstPasteWaitsForItsVisibleTail(t *testing.T) {
	prefix, tail := strings.Repeat("Context 中文\n", 120), "the final instruction"
	prompt := prefix + tail
	chip := fmt.Sprintf("[Pasted Content %d chars]", len([]rune(prefix)))
	cur := firstInputReady
	reads, sentTexts := 0, 0
	var sentKeys [][]string
	submittedWithTail := false
	var mu sync.Mutex
	err := codexstart.FirstInput(context.Background(), "w1:p1", prompt, codexstart.FirstInputPorts{
		Ready:          func(context.Context, string) error { return nil },
		ReadVisible:    func(context.Context, string) (string, error) { return cur, nil },
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendText: func(context.Context, string, string) error {
			mu.Lock()
			defer mu.Unlock()
			sentTexts++
			cur = "› " + chip + "\n\n  gpt-6 xhigh · /tmp/proj\n"
			return nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			mu.Lock()
			defer mu.Unlock()
			sentKeys = append(sentKeys, slices.Clone(keys))
			if slices.Equal(keys, []string{"enter"}) {
				submittedWithTail = reads >= 5
			}
			return nil
		},
		Paste:         func(p string) string { return p },
		InertControls: func(s string) string { return s },
		Screen: func(context.Context, string) (screen.CodexScreen, error) {
			mu.Lock()
			defer mu.Unlock()
			reads++
			if reads == 5 {
				cur = "› " + chip + tail + "\n\n  gpt-6 xhigh · /tmp/proj\n"
			}
			return screen.ReadCodex(cur), nil
		},
		Uncertain:         markUncertain,
		PromptUnconfirmed: func(view string) error { return fmt.Errorf("unconfirmed: %s", view) },
		Wait:              func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
		ConfirmTimeout:    time.Second,
		DialogPause:       time.Millisecond,
		Step:              time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !submittedWithTail || sentTexts != 1 || len(sentKeys) != 1 {
		t.Fatalf("submitted while the tail was in flight: reads=%d texts=%d keys=%v", reads, sentTexts, sentKeys)
	}
}

// Migrated from node/codex_start_input_test.go (Refs #41307, W13-5F).
// Waiting rows still protect a user's draft and never submit into a modal.
func TestCodexWaitingInputUpdateDoesNotOverwriteDraftOrLoop(t *testing.T) {
	for _, next := range []string{firstInputUpdate0169, "› somebody else's draft\n\n  gpt-6 xhigh · /tmp/proj\n"} {
		t.Run(next[:min(12, len(next))], func(t *testing.T) {
			steps := []string{firstInputReady, firstInputUpdate0169, next}
			idx := 0
			sentTexts := 0
			var sentKeys [][]string
			polls := 0
			err := codexstart.FirstInput(context.Background(), "w1:p1", "heading\nbody", codexstart.FirstInputPorts{
				Ready:          func(context.Context, string) error { return nil },
				ReadVisible:    func(context.Context, string) (string, error) { return steps[idx], nil },
				SkipUpdateKeys: codexask.SkipUpdateKeys,
				SendText: func(context.Context, string, string) error {
					sentTexts++
					if idx+1 < len(steps) {
						idx++
					}
					return nil
				},
				SendKeys: func(_ context.Context, _ string, keys ...string) error {
					sentKeys = append(sentKeys, slices.Clone(keys))
					if slices.Equal(keys, []string{"escape"}) && idx+1 < len(steps) {
						idx++
					}
					return nil
				},
				Paste:             func(p string) string { return p },
				InertControls:     func(s string) string { return s },
				Screen:            func(context.Context, string) (screen.CodexScreen, error) { return screen.ReadCodex(steps[idx]), nil },
				Uncertain:         markUncertain,
				PromptUnconfirmed: func(view string) error { return fmt.Errorf("unconfirmed: %s", view) },
				Wait: func(ctx context.Context, _ time.Duration) bool {
					if ctx.Err() != nil {
						return false
					}
					polls++
					return polls <= 6
				},
				ConfirmTimeout: time.Second,
				DialogPause:    time.Millisecond,
				Step:           time.Millisecond,
			})
			if err == nil || sentTexts != 1 || len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{"escape"}) {
				t.Fatalf("waiting input overwrote/submitted/looped: err=%v texts=%d keys=%v", err, sentTexts, sentKeys)
			}
		})
	}
}
