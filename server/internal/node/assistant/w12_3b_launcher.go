// Wave 12-3b local-launcher handshake: a launcher registered as Claude Code
// but run as the computer's own program must answer initialize before the
// first message. The process struct and its mutex stay in the node root; the
// core drives the narrow StartProc port.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// AwaitLocalLauncher asks a local launcher's program to initialize. One that
// does not answer is not Claude Code, or its script did not pass the
// arguments on: its process group is stopped and nothing is delivered. An
// exit the send path already has words for, or starts again, is left to it:
// of a resume (a conversation that cannot be resumed says why itself), a
// missing command, a session id still in use.
func AwaitLocalLauncher(ctx context.Context, d StartProc, answerWait, stopWait time.Duration, resume bool, logger *log.Logger) error {
	wait, cancel := context.WithTimeout(ctx, answerWait)
	err := d.ControlInitialize(wait)
	cancel()
	var refused *rpc.Error
	if ctx.Err() == nil && (err == nil || errors.As(err, &refused) && refused.Code == "assistant_control_failed") {
		return nil // it speaks Claude Code's protocol
	}
	if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
		_ = StartFailure(d) // waits for the exit and what it printed
		if resume || MissingCommand(d) || RefusedSessionID(d) || nodekit.MissingFrom(d.Launcher(), d.StderrTail(), false) != "" {
			return nil
		}
	}
	// Runner-aware stop: it marks p.stopped and sends the runner term/kill
	// request (or stops the direct child group), so a runner-hosted launcher is
	// reaped and its slot released instead of leaving an orphaned interactive
	// child. The external-adapter path below keeps the raw group sweep.
	d.Stop()
	select {
	case <-d.Exited():
	case <-time.After(stopWait):
		logger.Printf("assistant %s: stopping launcher %s's unanswering program took too long", d.ShortID(), d.Launcher())
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	text := i18n.T(i18n.From(ctx), "node-assistant-start.local_no_answer", i18n.Args{"launcher": d.Launcher()})
	if lines := d.StderrTail(); len(lines) > 0 {
		text += " " + d.RedactSecrets(strings.Join(lines, " | "))
	}
	return localLauncherRefusal(d.Launcher(), text)
}

// localLauncherRefusal matches the node's refusal envelope: delivered is
// none because nothing was sent, and the launcher is reported for diagnosis.
func localLauncherRefusal(launcher, message string) error {
	data := map[string]any{"delivered": "none", "launcher": launcher}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: message, Data: b}
}

// ConfirmExternalInitialize sends an external launcher's initialize request
// within controlTimeout, stops the process group on failure and waits for it
// to exit up to cleanupWait. A canceled parent context takes precedence and
// is mapped through adapterError; a timeout is reported as adapter_timeout;
// any other failure uses the start-failure classifier. A successful answer
// returns nil.
func ConfirmExternalInitialize(ctx context.Context, d StartProc, controlTimeout, cleanupWait time.Duration, adapterError func(error) error, logger *log.Logger) error {
	timeout, cancel := context.WithTimeout(ctx, controlTimeout)
	err := d.ControlInitialize(timeout)
	cancel()
	if err == nil && ctx.Err() == nil {
		return nil
	}
	d.StopProcessGroup()
	// The same waiter owns descendant cleanup and private settings. Bound the
	// join; an exhausted budget is unknown cleanup evidence, never a reason to
	// claim the process group is empty.
	select {
	case <-d.Exited():
	case <-time.After(cleanupWait):
		logger.Printf("assistant %s: external initialization cleanup budget exhausted", d.ShortID())
	}
	if ctx.Err() != nil {
		return adapterError(ctx.Err())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return d.ExternalRefusal(ctx, "adapter_timeout")
	}
	return StartFailure(d)
}
