package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/screen"
)

type uncertainErr struct{ err error }

func (e uncertainErr) Error() string { return "uncertain: " + e.err.Error() }
func (e uncertainErr) Unwrap() error { return e.err }

func markUncertain(err error) error {
	if err == nil {
		return nil
	}
	return uncertainErr{err: err}
}

func isUncertain(err error) bool {
	var u uncertainErr
	return errors.As(err, &u)
}

// TestConfirmSubmittedOutcomes covers the complete eight-outcome screen
// confirmation matrix migrated from server/internal/node/codex_submit_test.go.
func TestConfirmSubmittedOutcomes(t *testing.T) {
	const text = "Check the synthetic example."
	for _, outcome := range []string{
		"unchanged composer", "consumed", "consumed later", "changed draft",
		"dialog", "unknown screen", "read failure", "canceled",
	} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			success := outcome == "consumed" || outcome == "consumed later"
			reads := 0
			var onErrCalled bool
			errRead := errors.New("synthetic read failure")

			cur := screen.CodexScreen{View: screen.CodexComposer, Draft: text}
			switch outcome {
			case "consumed":
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: ""}
			case "changed draft":
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: "Keep this new draft."}
			case "dialog":
				cur = screen.CodexScreen{View: screen.CodexApproval}
			case "unknown screen":
				cur = screen.CodexScreen{View: screen.CodexUnknown}
			case "canceled":
				cancel()
			}

			polls := 0
			err := codexstart.ConfirmSubmitted(ctx, "pane-1", codexstart.ConfirmSubmittedPorts{
				Screen: func(context.Context, string) (screen.CodexScreen, error) {
					reads++
					if outcome == "read failure" {
						return screen.CodexScreen{}, errRead
					}
					if outcome == "consumed later" && reads >= 3 {
						return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
					}
					return cur, nil
				},
				OnError: func(_ string, err error) {
					if errors.Is(err, errRead) {
						onErrCalled = true
					}
				},
				Uncertain: markUncertain,
				Wait: func(c context.Context, _ time.Duration) bool {
					if c.Err() != nil {
						return false
					}
					polls++
					// Bound non-consumed outcomes deterministically without real sleeps.
					return success || polls <= 3
				},
				ConfirmTimeout: time.Second,
				Step:           time.Millisecond,
			})

			if success {
				if err != nil {
					t.Fatalf("consumed message failed: %v", err)
				}
				if outcome == "consumed later" && reads < 3 {
					t.Fatalf("confirm returned before consumption was observed: %d reads", reads)
				}
				return
			}
			if !isUncertain(err) {
				t.Fatalf("unconfirmed submission must be uncertain, got %v", err)
			}
			if outcome == "read failure" && !onErrCalled {
				t.Fatal("OnError hook was not notified on screen read failure")
			}
		})
	}
}

func TestTypeAndSubmit(t *testing.T) {
	const text = "Proceed with the agreed option."
	t.Run("submits_once_composer_shows_text", func(t *testing.T) {
		var pastes []string
		var keys [][]string
		reads := 0
		err := codexstart.TypeAndSubmit(context.Background(), "pane-1", text, func(draft, pasted string) bool {
			return draft == pasted
		}, codexstart.TypeAndSubmitPorts{
			SendText: func(_ context.Context, _ string, s string) error {
				pastes = append(pastes, s)
				return nil
			},
			SendKeys: func(_ context.Context, _ string, k ...string) error {
				keys = append(keys, k)
				return nil
			},
			Paste:         func(s string) string { return "<P>" + s + "</P>" },
			InertControls: func(s string) string { return s },
			Screen: func(context.Context, string) (screen.CodexScreen, error) {
				reads++
				if reads < 2 {
					return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
				}
				return screen.CodexScreen{View: screen.CodexComposer, Draft: text}, nil
			},
			Uncertain:   markUncertain,
			PasteUnseen: func(view string) error { return fmt.Errorf("unseen: %s", view) },
			Wait:        func(time.Duration) {},
			Timeout:     time.Second,
			Step:        time.Millisecond,
		})
		if err != nil {
			t.Fatalf("TypeAndSubmit: %v", err)
		}
		if len(pastes) != 1 || pastes[0] != "<P>"+text+"</P>" {
			t.Fatalf("pastes = %q", pastes)
		}
		if len(keys) != 1 || len(keys[0]) != 1 || keys[0][0] != "enter" {
			t.Fatalf("keys = %v, want single enter", keys)
		}
	})

	t.Run("unseen_timeout_does_not_press_enter", func(t *testing.T) {
		var keys int
		now := time.Unix(1700000000, 0)
		err := codexstart.TypeAndSubmit(context.Background(), "pane-1", text, func(string, string) bool {
			return false
		}, codexstart.TypeAndSubmitPorts{
			SendText: func(context.Context, string, string) error { return nil },
			SendKeys: func(context.Context, string, ...string) error {
				keys++
				return nil
			},
			Screen: func(context.Context, string) (screen.CodexScreen, error) {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
			},
			Uncertain:   markUncertain,
			PasteUnseen: func(view string) error { return fmt.Errorf("unseen: %s", view) },
			Wait: func(d time.Duration) {
				now = now.Add(d)
			},
			Now:     func() time.Time { return now },
			Timeout: 20 * time.Millisecond,
			Step:    10 * time.Millisecond,
		})
		if !isUncertain(err) || keys != 0 {
			t.Fatalf("err=%v keys=%d, want uncertain error with 0 enters", err, keys)
		}
	})
}
