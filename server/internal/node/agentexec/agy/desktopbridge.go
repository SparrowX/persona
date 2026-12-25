package agy

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// DesktopBridgeHub is the live local Antigravity Desktop hub descriptor the
// supervisor reads from ~/.gemini/antigravity/daemon/hub_<port>.json. The node
// package owns the discovery function and the root hub type; this record is the
// narrow value passed across the port.
type desktopBridgeHub struct {
	Dir      string
	PID      int
	HTTPPort int
}

// DesktopBridgeHub is the exported alias for the hub record.
type DesktopBridgeHub = desktopBridgeHub

// DesktopBridgeRunResult describes how one built-in companion run ended.
type desktopBridgeRunResult struct {
	Yielded   bool   // stopped for an external antigravity-desktop runtime
	Offline   bool   // stopped because Antigravity Desktop exited
	Restarted bool   // stopped so a fresh companion reconnects after a restart
	Connected bool   // said hello on runtime.sock at some point
	Exit      string // process exit status, set once it ran and exited by itself
}

// DesktopBridgeRunResult is the exported alias for the run result.
type DesktopBridgeRunResult = desktopBridgeRunResult

// DesktopBridgePeer is the narrow connection surface a companion peer exposes
// for the Desktop-restart drain decision. The node adapter wraps runtimeConn.
type DesktopBridgePeer interface {
	SuspendCalls()
	Pending() int
	ResumeCalls()
}

// DesktopBridgeProcess is the child process surface the run drives. The node
// adapter wraps *exec.Cmd; the library never names the root command type.
type DesktopBridgeProcess interface {
	StdoutPipe() (io.ReadCloser, error)
	StdinPipe() (io.WriteCloser, error)
	// RedirectStderr points the child's stderr at the stdout pipe writer.
	RedirectStderr()
	Start() error
	Wait() error
	Pid() int
	StateString() string
}

// DesktopBridgeDeps supplies the live root vars and RuntimeHost/registry
// closures the supervisor loop needs. Every timing var is read through a
// closure so tests that reassign it after starting the bridge are observed.
type desktopBridgeDeps struct {
	Now   func() time.Time
	After func(d time.Duration) <-chan time.Time

	RestartMin    func() time.Duration
	RestartMax    func() time.Duration
	FailedMax     func() time.Duration
	ProbeEvery    func() time.Duration
	Steady        func() time.Duration
	StopTimeout   func() time.Duration
	StartSettle   func() time.Duration
	MissingToStop func() int

	Logger func(format string, args ...any)
	Path   func() string

	FindHub     func() (DesktopBridgeHub, bool)
	Connected   func() bool
	State       func() (instance string, gotHello bool, active bool)
	NewInstance func() string

	BeginInstance     func(instance string)
	EndInstance       func(instance string)
	StartHelloWatch   func(ctx context.Context, instance string, pid int) func()
	ConnectedInstance func(instance string) bool

	StartCommand func(ctx context.Context, hub DesktopBridgeHub, instance string) (DesktopBridgeProcess, error)
	LogLines     func(r io.Reader, emit func(string))
	StopProcess  func(pid int, force bool) error

	Peers func(instance string) (DesktopBridgePeer, bool)
	Evict func(conn DesktopBridgePeer, reason string)
}

// DesktopBridgeDeps is the exported alias for the dependency port.
type DesktopBridgeDeps = desktopBridgeDeps

// DesktopBridgeLoop supervises built-in Antigravity Desktop companion runs:
// discovery, start settle, crash backoff and yield/offline/restart decisions.
// done is closed when the loop exits; wake nudges an immediate re-probe.
func DesktopBridgeLoop(d DesktopBridgeDeps, ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	wait := d.RestartMin()
	loggedMissingJS := false
	settled := d.StartSettle() <= 0
	for ctx.Err() == nil {
		hub, ok := d.FindHub()
		if !ok || d.Connected() {
			wait = d.RestartMin()
			settled = true
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(d.ProbeEvery()):
			}
			continue
		}
		if !settled {
			settled = true
			if !desktopBridgeWaitSettle(d, ctx, wake) {
				continue
			}
			hub, ok = d.FindHub()
			if !ok || d.Connected() {
				continue
			}
		}
		started := d.Now()
		run, err := desktopBridgeRun(d, ctx, hub, wake)
		if ctx.Err() != nil {
			return
		}
		if run.Connected {
			loggedMissingJS = false
		}
		if run.Yielded || run.Offline || run.Restarted {
			wait = d.RestartMin()
			continue
		}
		ran := d.Now().Sub(started)
		limit := d.RestartMax()
		if run.Exit != "" && !run.Connected {
			limit = d.FailedMax()
			d.Logger("antigravity-desktop runtime: companion exited (%s) after %s without connecting to %s (again in %s)",
				run.Exit, ran.Round(time.Millisecond), d.Path(), wait)
		} else {
			if ran > d.Steady() {
				wait = d.RestartMin()
			}
			wait = min(wait, limit)
			if err != nil {
				if strings.Contains(err.Error(), "Node.js") {
					if !loggedMissingJS {
						loggedMissingJS = true
						d.Logger("antigravity-desktop runtime: %v", err)
					}
				} else {
					d.Logger("antigravity-desktop runtime: %v (again in %s)", err, wait)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-d.After(wait):
		}
		wait = min(wait*2, limit)
	}
}

// desktopBridgeWaitSettle gives a reconnecting external LaunchAgent a brief
// window to connect before the first built-in companion spawns. It returns
// false when the context ended and the loop should re-probe.
func desktopBridgeWaitSettle(d DesktopBridgeDeps, ctx context.Context, wake <-chan struct{}) bool {
	settle := d.StartSettle()
	if settle <= 0 {
		return true
	}
	timer := time.NewTimer(settle)
	defer timer.Stop()
	for !d.Connected() {
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		case <-timer.C:
			return !d.Connected()
		}
	}
	return false
}

// DesktopBridgeRun drives one companion child to its end and reports why it
// stopped.
func DesktopBridgeRun(d DesktopBridgeDeps, ctx context.Context, hub DesktopBridgeHub, wake <-chan struct{}) (DesktopBridgeRunResult, error) {
	return desktopBridgeRun(d, ctx, hub, wake)
}

func desktopBridgeRun(d DesktopBridgeDeps, ctx context.Context, hub DesktopBridgeHub, wake <-chan struct{}) (DesktopBridgeRunResult, error) {
	instance := d.NewInstance()
	d.BeginInstance(instance)
	defer d.EndInstance(instance)
	connected := func() bool {
		return d.ConnectedInstance(instance)
	}

	cmd, err := d.StartCommand(ctx, hub, instance)
	if err != nil {
		return DesktopBridgeRunResult{}, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return DesktopBridgeRunResult{}, err
	}
	cmd.RedirectStderr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return DesktopBridgeRunResult{}, err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return DesktopBridgeRunResult{}, fmt.Errorf("start: %w", err)
	}
	stopHelloWait := d.StartHelloWatch(ctx, instance, cmd.Pid())
	defer stopHelloWait()
	d.Logger("antigravity-desktop runtime: running (pid %d)", cmd.Pid())
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		d.LogLines(out, func(line string) {
			d.Logger("antigravity-desktop runtime: %s", line)
		})
	}()
	exited := make(chan error, 1)
	go func() {
		<-logged
		err := cmd.Wait()
		stopHelloWait()
		exited <- err
	}()
	stopChild := func() {
		stopHelloWait()
		_ = d.StopProcess(cmd.Pid(), false)
		select {
		case <-exited:
		case <-time.After(d.StopTimeout()):
			_ = d.StopProcess(cmd.Pid(), true)
			<-exited
		}
	}
	probe := time.NewTicker(d.ProbeEvery())
	defer probe.Stop()
	missing := 0
	for {
		if builtin, external := d.Peers(instance); external {
			d.Logger("antigravity-desktop runtime: yielding to external antigravity-desktop runtime")
			stopChild()
			d.Evict(builtin, "antigravity-desktop runtime yielded to external runtime")
			return DesktopBridgeRunResult{Yielded: true, Connected: connected()}, nil
		}
		select {
		case err := <-exited:
			builtin, _ := d.Peers(instance)
			d.Evict(builtin, "antigravity-desktop runtime exited")
			status := "exited"
			if state := cmd.StateString(); state != "" {
				status = state
			} else if err != nil {
				status = err.Error()
			}
			return DesktopBridgeRunResult{Connected: connected(), Exit: status}, err
		case <-wake:
		case <-probe.C:
			cur, ok := d.FindHub()
			if !ok {
				missing++
				if missing >= d.MissingToStop() {
					builtin, _ := d.Peers(instance)
					d.Logger("antigravity-desktop runtime: Antigravity Desktop exited; stopping companion")
					stopChild()
					d.Evict(builtin, "Antigravity Desktop exited")
					return DesktopBridgeRunResult{Offline: true, Connected: connected()}, nil
				}
				continue
			}
			missing = 0
			if cur != hub {
				builtin, _ := d.Peers(instance)
				if builtin != nil {
					builtin.SuspendCalls()
					if builtin.Pending() > 0 {
						builtin.ResumeCalls()
						continue
					}
				}
				d.Logger("antigravity-desktop runtime: Antigravity Desktop restarted; restarting companion")
				stopChild()
				d.Evict(builtin, "Antigravity Desktop restarted")
				return DesktopBridgeRunResult{Restarted: true, Connected: connected()}, nil
			}
		case <-ctx.Done():
			builtin, _ := d.Peers(instance)
			stopChild()
			d.Evict(builtin, "antigravity-desktop runtime stopped")
			return DesktopBridgeRunResult{Connected: connected()}, ctx.Err()
		}
	}
}

// DesktopBridgeStarting reports whether the built-in companion is still
// starting up, or an active bridge is waiting for the Desktop hub to return.
func DesktopBridgeStarting(d DesktopBridgeDeps) bool {
	inst, gotHello, active := d.State()
	if inst != "" && !gotHello {
		return true
	}
	if active && !d.Connected() {
		_, ok := d.FindHub()
		return ok
	}
	return false
}
