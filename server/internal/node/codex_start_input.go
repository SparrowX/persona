package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/screen"
)

// typeCodexFirst handles only startup, including a waiting row's first message.
// The skip/replay state machine lives in codexstart.FirstInput; this method
// binds the node's pane, screen and localization boundaries.
func (n *Node) typeCodexFirst(ctx context.Context, pane, prompt string) error {
	return codexstart.FirstInput(ctx, pane, prompt, codexstart.FirstInputPorts{
		Ready: func(ctx context.Context, pane string) error { return n.codexReady(ctx, pane, true) },
		ReadVisible: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", screen.DialogLines)
		},
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendKeys:       n.sendKeys,
		SendText:       n.sendText,
		Paste:          func(prompt string) string { return pasteStart + prompt + pasteEnd },
		InertControls:  inertControls,
		Screen:         n.codexScreen,
		Uncertain:      uncertain,
		PromptUnconfirmed: func(view string) error {
			return uncertain(errors.New(i18n.T(i18n.Default, "node-codex-start.paste_unconfirmed", i18n.Args{"view": view})))
		},
		Wait:           sleepCtx,
		ConfirmTimeout: 4*time.Second + codexDialogPause,
		DialogPause:    codexDialogPause,
		Step:           codexStep,
	})
}
