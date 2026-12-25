//go:build !unix

package tuisubmit

import (
	"context"
	"errors"
	"os"
)

func lockTUIInputs(context.Context, string) (*os.File, error) {
	return nil, errors.New("interactive Claude Code input recovery requires Unix")
}

func tuiPaneProcessGone(InputPane) bool { return false }
