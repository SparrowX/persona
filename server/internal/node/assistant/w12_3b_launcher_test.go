package assistant

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// launcherProc records which cleanup surface the handshake paths use. It
// embeds StartProc so methods a branch does not reach stay unused; the
// embedded nil interface fails loudly if a test drives an unexpected path.
type launcherProc struct {
	StartProc

	exited chan struct{}

	initErr error

	stopCalls       int
	groupCalls      int
	externalRefusal error

	launcher string
	shortID  string
	lines    []string
}

func newLauncherProc(initErr error) *launcherProc {
	exited := make(chan struct{})
	close(exited)
	return &launcherProc{
		exited:          exited,
		initErr:         initErr,
		launcher:        "localcc",
		shortID:         "abc12345",
		externalRefusal: &rpc.Error{Code: "adapter_timeout"},
	}
}

func (p *launcherProc) ControlInitialize(context.Context) error { return p.initErr }
func (p *launcherProc) Exited() <-chan struct{}                 { return p.exited }
func (p *launcherProc) ShortID() string                         { return p.shortID }
func (p *launcherProc) Launcher() string                        { return p.launcher }
func (p *launcherProc) StderrTail() []string                    { return p.lines }
func (p *launcherProc) RedactSecrets(s string) string           { return s }

func (p *launcherProc) Stop() { p.stopCalls++ }

func (p *launcherProc) StopProcessGroup() { p.groupCalls++ }

func (p *launcherProc) ExternalRefusal(_ context.Context, code string) error {
	p.externalRefusal = &rpc.Error{Code: code}
	return p.externalRefusal
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

// A local launcher whose initialize handshake times out must run the
// runner-aware stop (p.stop equivalent): the stopped mark and runner
// term/kill request reap a runner-hosted interactive child and free its slot.
// The raw process-group sweep must not be used on this path.
func TestAwaitLocalLauncherHandshakeFailureUsesRunnerStop(t *testing.T) {
	proc := newLauncherProc(context.DeadlineExceeded)

	err := AwaitLocalLauncher(context.Background(), proc, time.Second, 10*time.Millisecond, false, discardLogger())
	if err == nil {
		t.Fatal("AwaitLocalLauncher returned nil error for an unanswered launcher")
	}
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %T, want *rpc.Error", err)
	}
	if rpcErr.Code != assistantwire.CodeAssistantStartFailed {
		t.Fatalf("code = %q, want %q", rpcErr.Code, assistantwire.CodeAssistantStartFailed)
	}
	if proc.stopCalls != 1 {
		t.Fatalf("runner-aware Stop calls = %d, want 1", proc.stopCalls)
	}
	if proc.groupCalls != 0 {
		t.Fatalf("raw StopProcessGroup calls = %d, want 0 on the local path", proc.groupCalls)
	}
}

// The external adapter timeout path keeps the direct, raw process-group
// termination; it must not route through the local launcher's lifecycle stop.
func TestConfirmExternalInitializeTimeoutUsesProcessGroupStop(t *testing.T) {
	proc := newLauncherProc(context.DeadlineExceeded)

	err := ConfirmExternalInitialize(
		context.Background(), proc, time.Second, 10*time.Millisecond,
		func(error) error { return nil }, discardLogger())
	if err == nil {
		t.Fatal("ConfirmExternalInitialize returned nil error for a timeout")
	}
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "adapter_timeout" {
		t.Fatalf("error = %v, want adapter_timeout rpc error", err)
	}
	if proc.groupCalls != 1 {
		t.Fatalf("raw StopProcessGroup calls = %d, want 1", proc.groupCalls)
	}
	if proc.stopCalls != 0 {
		t.Fatalf("runner-aware Stop calls = %d, want 0 on the external path", proc.stopCalls)
	}
}

// A successful initialize leaves both cleanup surfaces untouched.
func TestAwaitLocalLauncherSuccessSkipsStop(t *testing.T) {
	proc := newLauncherProc(nil)

	if err := AwaitLocalLauncher(context.Background(), proc, time.Second, 10*time.Millisecond, false, discardLogger()); err != nil {
		t.Fatalf("AwaitLocalLauncher = %v, want nil", err)
	}
	if proc.stopCalls != 0 || proc.groupCalls != 0 {
		t.Fatalf("cleanup calls stop=%d group=%d, want none", proc.stopCalls, proc.groupCalls)
	}
}
