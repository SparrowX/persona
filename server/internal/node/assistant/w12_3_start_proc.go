// Wave 12-3 assistant process startup classification and stderr tail. The
// process struct and its mutex stay in the node root; this package owns the
// exit/start failure classification, missing-command and session-id-in-use
// predicates and the stderr scanner behind the narrow StartProc port.
package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// StartProc is the assistantProc surface the startup classification reads.
// The node adapter copies state under the process lock where the original
// code did, so the core never touches the root struct or its mutex directly.
type StartProc interface {
	Ready() <-chan struct{}
	Exited() <-chan struct{}
	StderrDone() <-chan struct{}
	CloseStderrDone()
	StderrTail() []string
	SetStderrTail([]string)
	Launcher() string
	ID() string
	ShortID() string
	Born() time.Time
	Alive() bool
	HasStarted() bool
	SessionIDInUse() bool
	StdoutDone() <-chan struct{}
	RunnerExitStatus() (int, bool)
	CmdExitCode() (int, bool)
	// Stop mirrors assistantProc.stop(): it marks the process stopped and asks
	// the runner to terminate (then escalates), or stops a direct child's group.
	// It is the lifecycle-aware cleanup for a local launcher handshake failure.
	Stop()
	// StopProcessGroup kills the child process group directly, bypassing the
	// runner and the stopped mark; the external-adapter timeout path owns that
	// raw group sweep.
	StopProcessGroup()
	// ControlInitialize sends the JSON-RPC initialize control request; the
	// node adapter owns the request document.
	ControlInitialize(ctx context.Context) error
	RedactSecrets(string) string
	ExternalStderrCode(string) string
	ExternalRefusal(ctx context.Context, code string) error
	StopReason() string
	EarlyExit() time.Duration
	TailLimit() int
	StripANSI(string) string
	TakeFirstTurn() (dir, note string, ok bool)
	RecordWait() time.Duration
}

// AwaitStart waits for a fresh process to signal ready, classifying an
// external launcher timeout or an early exit.
func AwaitStart(d StartProc, wait time.Duration) error {
	if d.Ready() == nil {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-d.Ready():
		return nil
	case <-t.C:
		if proto.IsExternalLauncher(d.Launcher()) {
			d.StopProcessGroup()
			return d.ExternalRefusal(context.Background(), "adapter_timeout")
		}
		return nil
	case <-d.Exited():
	}
	select {
	case <-d.Ready(): // it printed and then exited: it did start
		return nil
	default:
	}
	return StartFailure(d)
}

// StartFailure is the error for a fresh process that exited before it started:
// how long it lived and its last stderr lines. It waits a little for the
// process and its stderr to be drained first.
func StartFailure(d StartProc) error {
	select {
	case <-d.Exited():
	case <-time.After(time.Second):
	}
	if done := d.StderrDone(); done != nil {
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
		}
	}
	lines := d.StderrTail()
	tail := strings.Join(lines, " | ")
	if proto.IsExternalLauncher(d.Launcher()) {
		code := "adapter_unavailable"
		if len(lines) > 0 {
			code = d.ExternalStderrCode(lines[len(lines)-1])
		}
		if code == "" {
			code = "adapter_unavailable"
		}
		return d.ExternalRefusal(context.Background(), code)
	}
	if tail == "" {
		tail = "\u6ca1\u6709\u8f93\u51fa"
	}
	// The error reaches the client and the log: keys are masked, the
	// conversation's id, which looks like one, is not.
	id := d.ID()
	if id == "" {
		id = "\x00"
	}
	tail = strings.ReplaceAll(d.RedactSecrets(strings.ReplaceAll(tail, id, "\x00")), "\x00", id)
	return fmt.Errorf("%s \u6ca1\u6709\u542f\u52a8\u8d77\u6765\uff08%s \u540e\u9000\u51fa\uff09\uff0c\u6d88\u606f\u6ca1\u6709\u9001\u8fbe\uff1a%s",
		d.Launcher(), time.Since(d.Born()).Round(100*time.Millisecond), tail)
}

// RefusedSessionID recognizes Claude's startup refusal for the process id.
// The runner can report exit while the node is still processing its last
// stdout line, so wait for the reader before deciding the CLI never started.
func RefusedSessionID(d StartProc) bool {
	if d.Alive() || d.HasStarted() {
		return false
	}
	if !d.SessionIDInUse() {
		return false
	}
	select {
	case <-d.StdoutDone():
		return !d.HasStarted()
	case <-time.After(500 * time.Millisecond):
		return false
	}
}

// MissingCommand reports whether the process exited because its shell found
// no such command (exit 127 / "command not found").
func MissingCommand(d StartProc) bool {
	select {
	case <-d.Exited():
	default:
		return false
	}
	if code, ok := d.RunnerExitStatus(); ok && code == 127 {
		return true
	}
	if code, ok := d.CmdExitCode(); ok && code == 127 {
		return true
	}
	for _, line := range d.StderrTail() {
		if strings.Contains(line, "command not found") {
			return true
		}
	}
	return false
}

// StartRefusal codes a failed start as a missing Claude/launcher command when
// the stderr makes that plain; otherwise it returns err unchanged.
func StartRefusal(d StartProc, err error) error {
	tail := d.StderrTail()
	code := nodekit.MissingFrom(d.Launcher(), tail, MissingCommand(d))
	if code == "" {
		return err
	}
	fields := map[string]string{"delivered": "none", "launcher": d.Launcher()}
	if program, ok := nodekit.LocalProgramMissing(d.Launcher(), tail); ok {
		fields["program"] = program
	}
	data, _ := json.Marshal(fields)
	return &rpc.Error{Code: code, Message: err.Error(), Data: data}
}

// StderrLines returns the last stderr lines the process printed.
func StderrLines(d StartProc) []string {
	return d.StderrTail()
}

// WatchStderr scans an assistant process's stderr, redacting and logging error
// lines and keeping the sanitized tail on the process for startup failure
// reporting. The node adapter closes the process stderr-done channel when the
// pipe ends.
func WatchStderr(d StartProc, logger *log.Logger, stderr io.ReadCloser) {
	id, launcher, born := d.ID(), d.Launcher(), d.Born()
	if d.StderrDone() != nil {
		defer d.CloseStderrDone()
	}
	defer stderr.Close()
	var tail []string
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		l := sc.Text()
		if proto.IsExternalLauncher(launcher) {
			l = d.ExternalStderrCode(l)
			if l == "" {
				continue
			}
		}
		if strings.Contains(l, "rror") {
			logger.Printf("assistant %s: %s", firstN(id, 8), d.RedactSecrets(l))
		}
		if clean := strings.TrimSpace(d.StripANSI(l)); clean != "" {
			tail = append(tail, clean)
			if len(tail) > d.TailLimit() {
				tail = tail[1:]
			}
			d.SetStderrTail(tail)
		}
	}
	if err := sc.Err(); err != nil {
		logger.Printf("assistant %s: stderr read: %v", firstN(id, 8), err)
		_, _ = io.Copy(io.Discard, stderr)
	}
	stopReason := d.StopReason()
	if stopReason != "" {
		logger.Printf("assistant %s: stopped by node after %s: %s", d.ShortID(), time.Since(born).Round(time.Millisecond), stopReason)
		return
	}
	if lived := time.Since(born); lived < d.EarlyExit() && len(tail) > 0 {
		logger.Printf("assistant %s: %s exited %s after it started: %s",
			firstN(id, 8), launcher, lived.Round(time.Millisecond), strings.Join(tail, " | "))
	}
}

// CheckFirstTurn reports whether a local launcher's new conversation ended
// its first turn without leaving its record in the chosen directory. It
// consumes the pending check once.
func CheckFirstTurn(d StartProc) (string, bool) {
	dir, note, ok := d.TakeFirstTurn()
	if !ok {
		return "", false
	}
	for deadline := time.Now().Add(d.RecordWait()); !nodekit.ClaudeProfileHasTranscript(dir, d.ID(), nil); {
		if time.Now().After(deadline) {
			return note, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", false
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
