package light

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	defaultCompanionRestartMin = time.Second
	defaultCompanionRestartMax = time.Minute
	// defaultCompanionFailedMax caps the wait after a companion that exited without ever saying hello on runtime.sock:
	// such an exit repeats until something on the machine changes (#12848).
	defaultCompanionFailedMax  = time.Hour
	defaultCompanionProbeEvery = 30 * time.Second
	defaultCompanionSteady     = 5 * time.Minute
	defaultCompanionStopWait   = 3 * time.Second
)

// CompanionRun describes how one run of a supervised built-in companion ended.
type CompanionRun struct {
	yielded   bool
	connected bool
	exit      string
}

// NewCompanionRun constructs a CompanionRun outcome.
func NewCompanionRun(yielded, connected bool, exit string) CompanionRun {
	return CompanionRun{yielded: yielded, connected: connected, exit: exit}
}

// Yielded reports whether the built-in companion stopped to yield to an external runtime.
func (r CompanionRun) Yielded() bool { return r.yielded }

// Connected reports whether the companion reached runtime.sock at least once before exiting.
func (r CompanionRun) Connected() bool { return r.connected }

// Exit returns the exited process status string, empty when the process did not exit on its own.
func (r CompanionRun) Exit() string { return r.exit }

// CompanionOption configures a CompanionSupervisor.
type CompanionOption func(*CompanionSupervisor)

// CompanionSupervisor runs the shared restart/backoff/yield supervision loop for built-in external companion
// runtimes (Kiro and OpenCode). All mutable settings live on the instance rather than package globals.
type CompanionSupervisor struct {
	label          string
	binLabel       string
	externalName   string
	instancePrefix string
	disabledEnv    string
	socketPath     string

	restartMin time.Duration
	restartMax time.Duration
	failedMax  time.Duration
	probeEvery time.Duration
	steady     time.Duration
	stopWait   time.Duration

	now   func() time.Time
	after func(time.Duration) <-chan time.Time

	seq *atomic.Uint64

	findBin       func() string
	hasExternal   func() bool
	onStart       func(instance string)
	onEnd         func(instance string)
	isConnected   func(instance string) bool
	watchHello    func(ctx context.Context) func()
	buildCmd      func(ctx context.Context, bin, instance string) (*exec.Cmd, error)
	checkExternal func(instance string) (external bool, dropBuiltin func())
	logf          func(format string, args ...any)
	runner        func(ctx context.Context, bin string, wake <-chan struct{}) (CompanionRun, error)
}

// NewCompanionSupervisor creates a CompanionSupervisor with production defaults and applies opts.
func NewCompanionSupervisor(opts ...CompanionOption) *CompanionSupervisor {
	s := &CompanionSupervisor{
		restartMin: defaultCompanionRestartMin,
		restartMax: defaultCompanionRestartMax,
		failedMax:  defaultCompanionFailedMax,
		probeEvery: defaultCompanionProbeEvery,
		steady:     defaultCompanionSteady,
		stopWait:   defaultCompanionStopWait,
		now:        time.Now,
		after:      time.After,
		seq:        new(atomic.Uint64),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.after == nil {
		s.after = time.After
	}
	if s.seq == nil {
		s.seq = new(atomic.Uint64)
	}
	if s.logf == nil {
		s.logf = func(string, ...any) {}
	}
	if s.findBin == nil {
		s.findBin = func() string { return "" }
	}
	if s.hasExternal == nil {
		s.hasExternal = func() bool { return false }
	}
	if s.isConnected == nil {
		s.isConnected = func(string) bool { return false }
	}
	if s.watchHello == nil {
		s.watchHello = func(context.Context) func() { return func() {} }
	}
	if s.checkExternal == nil {
		s.checkExternal = func(string) (bool, func()) { return false, nil }
	}
	return s
}

// WithCompanionIdentity sets the log labels, external runtime description, instance prefix, kill-switch env var,
// and runtime socket path shown in diagnostic logs.
func WithCompanionIdentity(label, binLabel, externalName, instancePrefix, disabledEnv, socketPath string) CompanionOption {
	return func(s *CompanionSupervisor) {
		s.label = label
		s.binLabel = binLabel
		s.externalName = externalName
		s.instancePrefix = instancePrefix
		s.disabledEnv = disabledEnv
		s.socketPath = socketPath
	}
}

// WithCompanionTimings overrides any non-zero supervision timing duration.
func WithCompanionTimings(restartMin, restartMax, failedMax, probeEvery, steady, stopWait time.Duration) CompanionOption {
	return func(s *CompanionSupervisor) {
		if restartMin > 0 {
			s.restartMin = restartMin
		}
		if restartMax > 0 {
			s.restartMax = restartMax
		}
		if failedMax > 0 {
			s.failedMax = failedMax
		}
		if probeEvery > 0 {
			s.probeEvery = probeEvery
		}
		if steady > 0 {
			s.steady = steady
		}
		if stopWait > 0 {
			s.stopWait = stopWait
		}
	}
}

// WithCompanionClock overrides the clock and restart backoff wait function (used in tests).
func WithCompanionClock(now func() time.Time, after func(time.Duration) <-chan time.Time) CompanionOption {
	return func(s *CompanionSupervisor) {
		if now != nil {
			s.now = now
		}
		if after != nil {
			s.after = after
		}
	}
}

// WithCompanionSequence supplies a shared monotonic instance sequence counter.
func WithCompanionSequence(seq *atomic.Uint64) CompanionOption {
	return func(s *CompanionSupervisor) {
		if seq != nil {
			s.seq = seq
		}
	}
}

// WithCompanionFindBin sets the executable lookup function.
func WithCompanionFindBin(fn func() string) CompanionOption {
	return func(s *CompanionSupervisor) {
		if fn != nil {
			s.findBin = fn
		}
	}
}

// WithCompanionCommand sets the command builder for launching the companion.
func WithCompanionCommand(fn func(ctx context.Context, bin, instance string) (*exec.Cmd, error)) CompanionOption {
	return func(s *CompanionSupervisor) {
		if fn != nil {
			s.buildCmd = fn
		}
	}
}

// WithCompanionPeers wires external-peer detection and built-in peer eviction.
func WithCompanionPeers(hasExternal func() bool, checkExternal func(instance string) (external bool, dropBuiltin func())) CompanionOption {
	return func(s *CompanionSupervisor) {
		if hasExternal != nil {
			s.hasExternal = hasExternal
		}
		if checkExternal != nil {
			s.checkExternal = checkExternal
		}
	}
}

// WithCompanionHelloHooks wires run start/end instance bookkeeping, hello status checks, and hello-wait watching.
func WithCompanionHelloHooks(onStart, onEnd func(instance string), isConnected func(instance string) bool, watchHello func(ctx context.Context) func()) CompanionOption {
	return func(s *CompanionSupervisor) {
		s.onStart = onStart
		s.onEnd = onEnd
		if isConnected != nil {
			s.isConnected = isConnected
		}
		if watchHello != nil {
			s.watchHello = watchHello
		}
	}
}

// WithCompanionLogger sets the logger callback.
func WithCompanionLogger(logf func(format string, args ...any)) CompanionOption {
	return func(s *CompanionSupervisor) {
		if logf != nil {
			s.logf = logf
		}
	}
}

// Loop supervises the built-in companion until ctx ends, probing when idle, yielding to external runtimes, and
// backing off on failures (up to failedMax when a companion exits without ever connecting).
func (s *CompanionSupervisor) Loop(ctx context.Context, wake <-chan struct{}) {
	wait := s.restartMin
	loggedMissingJS := false
	idle := func() bool {
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		case <-time.After(s.probeEvery):
		}
		return true
	}
	for ctx.Err() == nil {
		if s.disabledEnv != "" && BridgeDisabled(s.disabledEnv) {
			if !idle() {
				return
			}
			continue
		}
		bin := s.findBin()
		if bin == "" || s.hasExternal() {
			if !idle() {
				return
			}
			continue
		}
		started := s.now()
		run, err := s.run(ctx, bin, wake)
		if ctx.Err() != nil {
			return
		}
		if run.yielded {
			wait = s.restartMin
			continue
		}
		ran := s.now().Sub(started)
		limit := s.restartMax
		if run.exit != "" && !run.connected {
			// It ran but never reached the node: say so even for exit 0, and back off far longer (#12848).
			limit = s.failedMax
			s.logf("%s: companion exited (%s) after %s without connecting to %s (again in %s)",
				s.label, run.exit, ran.Round(time.Millisecond), s.socketPath, wait)
		} else {
			if ran > s.steady {
				wait = s.restartMin
			}
			wait = min(wait, limit)
			if err != nil {
				if strings.Contains(err.Error(), "Node.js") {
					if !loggedMissingJS {
						loggedMissingJS = true
						s.logf("%s: %v", s.label, err)
					}
				} else {
					s.logf("%s: %v (again in %s)", s.label, err, wait)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.after(wait):
		}
		wait = min(wait*2, limit)
	}
}

func (s *CompanionSupervisor) run(ctx context.Context, bin string, wake <-chan struct{}) (CompanionRun, error) {
	if s.runner != nil {
		return s.runner(ctx, bin, wake)
	}
	return s.RunOnce(ctx, bin, wake)
}

// RunOnce launches one built-in companion instance and supervises it until it exits, yields to an external runtime, or
// ctx is canceled.
func (s *CompanionSupervisor) RunOnce(ctx context.Context, bin string, wake <-chan struct{}) (CompanionRun, error) {
	instance := fmt.Sprintf("%s-%d-%d", s.instancePrefix, os.Getpid(), s.seq.Add(1))
	if s.onStart != nil {
		s.onStart(instance)
	}
	defer func() {
		if s.onEnd != nil {
			s.onEnd(instance)
		}
	}()
	connected := func() bool { return s.isConnected(instance) }

	if s.buildCmd == nil {
		return CompanionRun{}, fmt.Errorf("%s: no command builder configured", s.label)
	}
	cmd, err := s.buildCmd(ctx, bin, instance)
	if err != nil {
		return CompanionRun{}, err
	}
	cmd.SysProcAttr = osproc.GroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return CompanionRun{}, err
	}
	cmd.Stderr = cmd.Stdout
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return CompanionRun{}, err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return CompanionRun{}, fmt.Errorf("start: %w", err)
	}
	stopHelloWait := s.watchHello(ctx)
	defer stopHelloWait()
	s.logf("%s: running (pid %d, %s %s)", s.label, cmd.Process.Pid, s.binLabel, bin)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		LogLines(out, func(line string) { s.logf("%s: %s", s.label, line) })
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
		_ = osproc.StopGroup(cmd.Process.Pid, false)
		select {
		case <-exited:
		case <-time.After(s.stopWait):
			_ = osproc.StopGroup(cmd.Process.Pid, true)
			<-exited
		}
	}
	for {
		if external, dropBuiltin := s.checkExternal(instance); external {
			s.logf("%s: yielding to %s", s.label, s.externalName)
			stopChild()
			if dropBuiltin != nil {
				dropBuiltin()
			}
			return CompanionRun{yielded: true, connected: connected()}, nil
		}
		select {
		case err := <-exited:
			status := "exited"
			if cmd.ProcessState != nil {
				status = cmd.ProcessState.String()
			} else if err != nil {
				status = err.Error()
			}
			return CompanionRun{connected: connected(), exit: status}, err
		case <-wake:
		case <-ctx.Done():
			stopChild()
			return CompanionRun{connected: connected()}, ctx.Err()
		}
	}
}
