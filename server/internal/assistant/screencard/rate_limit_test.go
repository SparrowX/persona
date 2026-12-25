package screencard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestRateLimitCardAndRefusal(t *testing.T) {
	text := fixture(t, "codex-0.175-rate-limit-picker.txt")
	parsed := screen.ParseDialog(text)
	target := proto.Session{MachineID: "box", SessionID: "worker", Agent: "codex", Status: proto.StatusBlocked}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		d := Dialog(text, parsed.Rev, lang)
		ix := Interaction("box", target, text, d, time.Now())
		if ix.Kind != proto.IxScreen || ix.TerminalOnly || len(d.Options) != 3 || d.Options[2].Detail == "" {
			t.Fatalf("card: %+v", ix)
		}
		for _, o := range d.Options {
			p, err := Answer("worker", d, proto.Resolution{Option: o.Key})
			if err != nil || p["rev"] != parsed.Rev || p["option"] != o.Key {
				t.Fatalf("answer: %v %v", p, err)
			}
		}
		b := platformtest.NewBase(t)
		b.SetHello(assistantwire.Hello{Locale: string(lang)})
		b.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
			if machine != "box" || method != "session.screen" {
				t.Fatalf("unexpected call %s %s", machine, method)
			}
			return map[string]any{"text": text}, nil
		})
		err := Refusal(t.Context(), b, target, &rpc.Error{Code: "dialog_open", Message: "generic", Data: json.RawMessage(`{"delivered":"none"}`)})
		var re *rpc.Error
		if !errors.As(err, &re) || !strings.Contains(re.Message, "worker") || !strings.Contains(re.Message, parsed.Question) {
			t.Fatalf("refusal: %v", err)
		}
		var data map[string]any
		if json.Unmarshal(re.Data, &data) != nil || data["delivered"] != "none" || data["machine_id"] != "box" || data["session_id"] != "worker" {
			t.Fatalf("context: %s", re.Data)
		}
	}
}

func TestCodexHooksReviewCardPreservesTerminalOnlyAcrossLayouts(t *testing.T) {
	rateLimitLines := strings.Split(fixture(t, "codex-0.169-rate-limit-picker.txt"), "\n")
	rateLimitPrefix := strings.Join(rateLimitLines[:10], "\n") + "\n"
	asyncCollapsedLines := strings.Split(fixture(t, "codex-0.163.0-async-collapsed-120.txt"), "\n")
	asyncCollapsedPrefix := strings.Join(asyncCollapsedLines[31:36], "\n") + "\n"
	asyncCollapsedQuestionBullet := asyncCollapsedLines[23] + "\n"
	const wrappedHooks = "  Hooks need review\n" +
		"  1 hook is new or changed.\n" +
		"  Hooks can run outside the sandbox after you trust\n" +
		"  them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	const blankAfterTitleHooks = "  Hooks need review\n\n" +
		"  1 hook is new or changed.\n" +
		"  Hooks can run outside the sandbox after you trust\n" +
		"  them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"

	target := proto.Session{MachineID: "box", SessionID: "worker", Agent: "codex", Status: proto.StatusBlocked}
	cases := map[string]string{
		"wrapped":                         wrappedHooks,
		"bullet_then_blank_after_heading": "• Done\n" + blankAfterTitleHooks,
		"bullet_question_then_blank":      asyncCollapsedQuestionBullet + blankAfterTitleHooks,
		"bullet_colon_then_blank":         "• Done:\n" + blankAfterTitleHooks,
		"bullet_single_line_body": "• Done\n" +
			"  Hooks need review\n\n" +
			"  Hooks can run outside the sandbox after you trust them.\n\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"bullet_wrapped_count_body": "• Done\n" +
			"  Hooks need review\n\n" +
			"  1 hook is new or\n" +
			"  changed.\n" +
			"  Hooks can run outside the sandbox after you trust\n" +
			"  them.\n\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"wrapped_heading": "  Hooks need\n" +
			"  review\n" +
			"  1 hook is new or changed.\n" +
			"  Hooks can run outside the sandbox after you trust\n" +
			"  them.\n\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"wide_history_50_cols": "• " + strings.Repeat("A", 48) + "\n" + wrappedHooks,
		"wide_english_history_no_punct": "• Checked the workspace hooks configuration across all active projects\n" +
			blankAfterTitleHooks,
		"rate_limit_edit_history":   rateLimitPrefix + wrappedHooks,
		"git_status_multiline":      "• Ran git status\n  On branch main\n  Changes not staged for commit:\n    modified: hooks.json\n\n" + wrappedHooks,
		"wide_history_upper_q_wrap": "• Checked the repository and updated the configuration for the\n  API client?\n\n" + wrappedHooks,
		"async_collapsed_queued_q":  asyncCollapsedPrefix + wrappedHooks,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			parsed := screen.ParseDialog(text)
			if parsed == nil {
				t.Fatal("dialog did not parse")
			}
			d := Dialog(text, parsed.Rev, i18n.En)
			ix := Interaction("box", target, text, d, time.Now())
			if !ix.TerminalOnly {
				t.Fatalf("TerminalOnly = false, want true: question=%q detail=%q", d.Question, d.Detail)
			}
			if d.Question != "Hooks need review" {
				t.Fatalf("question = %q, want %q", d.Question, "Hooks need review")
			}
		})
	}

	nonHooks := map[string]string{
		"historical_question_heading": "• Did you see Hooks need review?\n\n" +
			"  Choose an action\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_question_with_real_question": "• Did you see Hooks need review?\n\n" +
			"  Choose an action?\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_body_hooks_then_choose": "• Did you see this?\n" +
			"  Hooks need review\n\n" +
			"  Choose an action\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_body_hooks_then_choose_with_prose": "• Did you see this?\n" +
			"  Hooks need review\n\n" +
			"  Choose an action\n" +
			"  Pick one option.\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_body_hooks_then_period_action_with_prose": "• Did you see this?\n" +
			"  Hooks need review\n\n" +
			"  Choose an action.\n" +
			"  Pick one option.\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_body_hooks_then_period_action_blank_prose": "• Did you see this?\n" +
			"  Hooks need review\n\n" +
			"  Choose an action.\n\n" +
			"  Pick one option.\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_body_hooks_then_wrapped_period_action": "• Did you see this?\n" +
			"  Hooks need review\n\n" +
			"  Choose an action\n" +
			"  to continue.\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"historical_body_hooks_then_prose_then_choose": "• Did you see this?\n" +
			"  Hooks need review\n\n" +
			"  Earlier check passed.\n\n" +
			"  Choose an action\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
		"deeper_indented_hooks_sub_output": "• Checked repository\n" +
			"    Hooks need review\n\n" +
			"  Hooks can run outside the sandbox after you trust them.\n" +
			"› 1. Review hooks\n" +
			"  2. Trust all and continue\n" +
			"  3. Continue without trusting (hooks won't run)\n\n" +
			"  enter confirm · esc skip\n",
	}
	for name, text := range nonHooks {
		t.Run(name, func(t *testing.T) {
			parsed := screen.ParseDialog(text)
			if parsed == nil {
				t.Fatal("dialog did not parse")
			}
			d := Dialog(text, parsed.Rev, i18n.En)
			ix := Interaction("box", target, text, d, time.Now())
			if ix.TerminalOnly {
				t.Fatalf("TerminalOnly = true, want false: question=%q detail=%q", d.Question, d.Detail)
			}
		})
	}
}

func TestDialogFallbackLegacyRevSeparatesScrolledUnboxedCommands(t *testing.T) {
	base := fixture(t, "codex-0.163.0-exec-approval-120.txt")
	rowPad := strings.Repeat("  Row\n", 30)
	for name, marker := range map[string]string{
		"indented_dots": "  ........",
		"block_char":    "  █",
		"col0_banner":   strings.Repeat(".", 44),
	} {
		t.Run(name, func(t *testing.T) {
			build := func(tag string) string {
				cmd := "  $ curl -sI https://example.com | head -1; printf " + tag + "; cat <<'EOF'\n" + marker + "\n" + rowPad + "  EOF\n"
				read, _ := screen.DialogRead(strings.Replace(base, "  $ curl -sI https://example.com | head -1\n", cmd, 1))
				return read
			}
			a := Dialog(build("alpha"), "", i18n.En)
			b := Dialog(build("beta"), "", i18n.En)
			if a == nil || b == nil {
				t.Fatalf("scrolled unboxed commands did not parse: a=%v b=%v", a, b)
			}
			if a.Rev == b.Rev {
				t.Fatalf("fallback LegacyRev collided on scrolled unboxed commands: %s", a.Rev)
			}
			aShown := a.Question + "\n" + a.Detail
			bShown := b.Question + "\n" + b.Detail
			if !strings.Contains(aShown, "printf alpha") || !strings.Contains(bShown, "printf beta") || aShown == bShown {
				t.Fatalf("card hid leading command row: a=%q b=%q", aShown, bShown)
			}
		})
	}
}

func TestDialogFallbackLegacyRevMatchesPre5538AcrossHistoricalQuestions(t *testing.T) {
	cases := map[string]struct {
		text string
		want string
	}{
		"historical_hooks_question": {
			text: "• Did you see Hooks need review?\n\n" +
				"  Choose an action\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			want: "88bd077e6ccc",
		},
		"ordinary_yes_no_after_history_question": {
			text: "• Did you see this?\n\n" +
				"  Choose an action\n" +
				"› 1. Yes\n" +
				"  2. No\n\n" +
				"  enter confirm · esc skip\n",
			want: "44309d74763e",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := Dialog(tc.text, "", i18n.En)
			if d == nil {
				t.Fatal("dialog did not parse")
			}
			if d.Question != "Choose an action" {
				t.Fatalf("question = %q, want %q", d.Question, "Choose an action")
			}
			if d.Rev != tc.want {
				t.Fatalf("fallback LegacyRev = %s, want baseline %s", d.Rev, tc.want)
			}
		})
	}
}
