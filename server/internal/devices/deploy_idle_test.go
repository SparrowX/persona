package devices

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An automatic update of a node that cannot hand over (a non-resident `personad node --stdio` over ssh) waits until
// nothing on the machine is at work: the upload and the reconnect that restarts the node would otherwise cut its
// Agents off mid-turn (#23086). A manual Redeploy still goes at once.

var busyRows = []proto.Session{{SessionID: "s1", State: proto.StateWorking, Status: proto.StatusWorking}}

// busyStdioMachine connects an ssh machine whose non-resident node runs another build than the hub's and has an Agent
// at work. The manager asks a busy node again after a millisecond, so the wait shows in the node's sessions.list calls.
func busyStdioMachine(t *testing.T, ctx context.Context, auto bool) (*Devices, *Machine, *buildNode, string) {
	t.Helper()
	return stdioMachineWith(t, ctx, auto, busyRows)
}

// stdioMachineWith is busyStdioMachine with rows as the node's sessions; prep runs before the machine connects.
func stdioMachineWith(t *testing.T, ctx context.Context, auto bool, rows []proto.Session, prep ...func(*Devices, *Machine)) (*Devices, *Machine, *buildNode, string) {
	t.Helper()
	hubNodeBinary(t, "linux", "amd64", "hub-build") // builds the binary with the go tool, before fakeSSH replaces PATH
	calls := fakeSSH(t)
	d := newTestDevices(t)
	d.mu.Lock()
	d.cfg.HubVersion = "hub-build"
	d.cfg.AutoUpdateNodes = auto
	d.ctx = ctx // the manager's context: the deployment runs under it
	d.mu.Unlock()
	n := &buildNode{
		info: proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Version: "old-build"},
		rows: rows,
	}
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh", SSHHost: "box.invalid"})
	m.deployRetry = time.Millisecond
	m.dialNode = n.dial
	for _, f := range prep {
		f(d, m)
	}
	d.addEntry(m)
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, 5*time.Second, "box connected", func() bool { return m.reachable() && n.seen("sessions.list") > 0 })
	m.mu.Lock()
	linked := m.rpcDeploymentLocked()
	m.mu.Unlock()
	if linked {
		t.Fatal("the fixture must exercise the non-RPC ssh deploy")
	}
	return d, m, n, calls
}

func deployState(m *Machine) (deploying bool, phase string, handoff bool, deployErr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deploying, m.deployPhase, m.updateHandoff, m.deployErr
}

func (n *buildNode) setRows(rows []proto.Session) {
	n.mu.Lock()
	n.rows = rows
	n.mu.Unlock()
}

// waitAskedAgain waits until the node has been asked whether it is idle three more times, or something was sent over
// ssh: the machine is then either held by the gate or already being restarted.
func waitAskedAgain(t *testing.T, n *buildNode, calls string) {
	t.Helper()
	base := n.seen("sessions.list")
	eventually(t, 5*time.Second, "the busy node asked again or the build sent", func() bool {
		return len(sshCalls(t, calls)) > 0 || n.seen("sessions.list") >= base+3
	})
}

func deployRecord(t *testing.T, d *Devices, m *Machine) (nodeDeployRecord, bool) {
	t.Helper()
	var record nodeDeployRecord
	found, err := d.opts.Store.(*memStore).Setting(context.Background(), m.deployRecordKey(), &record)
	if err != nil {
		t.Fatal(err)
	}
	return record, found
}

func TestAutoUpdateOfBusyStdioNodeWaitsForIdle(t *testing.T) {
	d, m, n, calls := busyStdioMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	deploying, phase, handoff, _ := deployState(m)
	if !deploying || phase != "waiting_idle" {
		t.Fatalf("busy machine: deploying=%v phase=%q, want waiting_idle", deploying, phase)
	}
	if handoff {
		t.Fatal("waiting for idle paused new headless turns")
	}
	if _, found := deployRecord(t, d, m); found {
		t.Fatal("an update still waiting recorded an outcome")
	}

	// The fleet update does not wait on a machine whose work goes on.
	fleet := make(chan struct{})
	go func() { defer close(fleet); d.updateNodes(context.Background()) }()
	select {
	case <-fleet:
	case <-time.After(10 * time.Second):
		t.Fatal("updateNodes held on a machine waiting for idle")
	}

	// Idle now: the build goes, and its outcome is kept (this fake ssh refuses, so it is a failure).
	n.setRows(nil)
	eventually(t, 5*time.Second, "the build sent once idle", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
	if record, _ := deployRecord(t, d, m); record.State != "failed" {
		t.Fatalf("record after an install the fake ssh refused: %+v", record)
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("ssh called %d times, want 1", got)
	}
}

// A manual Redeploy is not held: the owner chose to restart the node now.
func TestManualRedeployOfBusyStdioNodeGoesAtOnce(t *testing.T) {
	d, _, n, calls := busyStdioMachine(t, context.Background(), false)
	before := n.seen("sessions.list")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "box"); err == nil {
		t.Fatal("the fake ssh refuses every install, Redeploy reported success")
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("Redeploy of a busy machine called ssh %d times, want 1", got)
	}
	if got := n.seen("sessions.list"); got > before+1 {
		t.Fatalf("Redeploy waited for idle: sessions.list asked %d times", got-before)
	}
}

// A manual Redeploy that joins an automatic update waiting for idle makes it go at once.
func TestManualRedeployPromotesAutoUpdateWaitingForIdle(t *testing.T) {
	d, m, n, calls := busyStdioMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "box"); err == nil {
		t.Fatal("the fake ssh refuses every install, Redeploy reported success")
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("ssh called %d times, want 1", got)
	}
	if deploying, _, _, deployErr := deployState(m); deploying || deployErr == "" {
		t.Fatalf("after Redeploy: deploying=%v err=%q", deploying, deployErr)
	}
}

// A wait the hub gives up (here it shuts down) ends the run and records nothing, so the next connection or fleet
// update sends the same build again.
func TestAutoUpdateWaitingForIdleEndsOnShutdownWithoutRecord(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	d, m, n, calls := busyStdioMachine(t, ctx, true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	shutdown()
	eventually(t, 5*time.Second, "the run ended", func() bool {
		deploying, _, _, _ := deployState(m)
		return !deploying
	})
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	if record, found := deployRecord(t, d, m); found {
		t.Fatalf("a deferred update recorded %+v", record)
	}
	if _, _, _, deployErr := deployState(m); deployErr != "" {
		t.Fatalf("a deferred update shows an error: %q", deployErr)
	}
}

// Agents in a terminal host (herdr, the Herdr App, Orca) run in that app's process and go on through the node's
// restart: however busy they are, they do not hold an automatic update of a node that does not report update_busy, as
// no build since #23899 does (#24458).
func TestAutoUpdateGoesPastAgentsInTerminalHosts(t *testing.T) {
	terminals := []proto.Session{
		{SessionID: "p1", Host: proto.EngineHerdr, PaneID: "w1:p1", State: proto.StateWorking, Status: proto.StatusWorking,
			Background: []proto.BackgroundTask{{ID: "b1", Kind: proto.BackgroundTaskKindShell}}},
		{SessionID: "p2", Host: proto.EngineHerdrCore, State: proto.StateNeedsYou, PendingInteractions: 1,
			Subagents: []proto.Subagent{{ID: "a1", Running: true}}},
		{SessionID: "p3", Host: proto.EngineOrca, Status: proto.StatusWorking},
	}
	d, m, _, calls := stdioMachineWith(t, context.Background(), true, terminals)
	eventually(t, 5*time.Second, "the build sent while Agents in terminal hosts worked", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
}

func TestRestartCutsOnlyWhatTheNodeHolds(t *testing.T) {
	for _, c := range []struct {
		name string
		s    proto.Session
		cuts bool
	}{
		{"headless conversation at work", proto.Session{State: proto.StateWorking}, true},
		{"headless conversation waiting on its background", proto.Session{Background: []proto.BackgroundTask{{ID: "b1"}}}, true},
		{"headless conversation asking on the phone", proto.Session{PendingInteractions: 1}, true},
		{"headless conversation, idle", proto.Session{State: proto.StateIdle}, false},
		{"Agent in a host the node does not name", proto.Session{Host: "botmux", Status: proto.StatusWorking}, true},
		{"Agent in herdr at work", proto.Session{Host: proto.EngineHerdr, State: proto.StateWorking, Status: proto.StatusWorking}, false},
		{"Agent in the Herdr App asking on the phone", proto.Session{Host: proto.EngineHerdrCore, State: proto.StateNeedsYou, PendingInteractions: 1}, false},
		{"Agent in Orca with running subagents", proto.Session{Host: proto.EngineOrca, Subagents: []proto.Subagent{{ID: "a1", Running: true}}}, false},
		{"Agent in herdr still starting", proto.Session{Host: proto.EngineHerdr, Starting: true}, true},
	} {
		if got := restartCutsWork(c.s); got != c.cuts {
			t.Errorf("%s: restartCutsWork = %v, want %v", c.name, got, c.cuts)
		}
	}
}

// Sessions whose process the node did not start and does not parent go on through its restart as herdr's do: a Claude
// Code the node finds running in a terminal of the user's (a tmux pane, screen, a plain one) or in Claude's desktop app,
// and the Agents a runtime engine's own daemon runs (Paseo, Cindy, T3 Code), which the node only bridges to (#24458).
// What the node itself runs or cannot say it does not run still holds the update.
func TestRestartCutsNothingTheNodeDoesNotRun(t *testing.T) {
	for _, c := range []struct {
		name string
		s    proto.Session
		cuts bool
	}{
		{"Claude in a tmux pane of the user's, at work", proto.Session{SourceKind: proto.SourceClaudeTerminal, Host: "tmux", PaneID: "tmux:%11",
			State: proto.StateWorking, Status: proto.StatusWorking}, false},
		{"Claude in a terminal of the user's, waiting on the computer", proto.Session{SourceKind: proto.SourceClaudeTerminal,
			State: proto.StateNeedsYou, Status: proto.StatusBlocked}, false},
		{"Claude in a terminal of the user's, with background work", proto.Session{SourceKind: proto.SourceClaudeTerminal,
			Background: []proto.BackgroundTask{{ID: "b1"}}}, false},
		{"Claude's desktop app at work", proto.Session{SourceKind: proto.SourceClaudeDesktop, Status: proto.StatusWorking}, false},
		{"Paseo's Agent at work", proto.Session{SourceKind: proto.SourceRuntime, Host: proto.EnginePaseo, Status: proto.StatusWorking}, false},
		{"Cindy's Agent asking on the phone", proto.Session{SourceKind: proto.SourceRuntime, Host: proto.EngineCindy, PendingInteractions: 1}, false},
		{"T3 Code's thread at work", proto.Session{SourceKind: proto.SourceRuntime, Host: proto.EngineT3Code, State: proto.StateWorking}, false},
		{"a runtime's session in no engine (the node may run it)", proto.Session{SourceKind: proto.SourceRuntime, Status: proto.StatusWorking}, true},
		{"Claude's own background session at work", proto.Session{SourceKind: proto.SourceClaudeBg, Status: proto.StatusWorking}, true},
		{"Claude in a terminal of the user's, still starting", proto.Session{SourceKind: proto.SourceClaudeTerminal, Starting: true}, true},
		{"Paseo's Agent still starting", proto.Session{Host: proto.EnginePaseo, Starting: true}, true},
	} {
		if got := restartCutsWork(c.s); got != c.cuts {
			t.Errorf("%s: restartCutsWork = %v, want %v", c.name, got, c.cuts)
		}
	}
}

// A computer whose only work is Claude in the user's tmux and terminals and a Paseo Agent gets the build at once.
func TestAutoUpdateGoesPastSessionsTheNodeDoesNotRun(t *testing.T) {
	outside := []proto.Session{
		{SessionID: "t1", SourceKind: proto.SourceClaudeTerminal, Host: "tmux", PaneID: "tmux:%11", State: proto.StateWorking, Status: proto.StatusWorking},
		{SessionID: "t2", SourceKind: proto.SourceClaudeTerminal, State: proto.StateNeedsYou, Status: proto.StatusBlocked},
		{SessionID: "r1", SourceKind: proto.SourceRuntime, Host: proto.EnginePaseo, State: proto.StateWorking, Status: proto.StatusWorking},
	}
	d, m, _, calls := stdioMachineWith(t, context.Background(), true, outside)
	eventually(t, 5*time.Second, "the build sent while sessions the node does not run worked", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
}

// idleLogMachine is stdioMachineWith whose manager log is kept, with every as the most often the wait says its holders
// changed.
func idleLogMachine(t *testing.T, ctx context.Context, rows []proto.Session, every time.Duration) (*Devices, *Machine, *buildNode, string, *benchLog) {
	t.Helper()
	logs := &benchLog{}
	d, m, n, calls := stdioMachineWith(t, ctx, true, rows, func(d *Devices, m *Machine) {
		d.logf = func(f string, a ...any) { logs.add(fmt.Sprintf(f, a...)) }
		m.deployIdleLogEvery = every
	})
	return d, m, n, calls, logs
}

// waitLines are the lines of the wait for idle.
func waitLines(logs *benchLog) []string {
	var out []string
	for _, l := range logs.since(0) {
		if strings.Contains(l, "idle") {
			out = append(out, l)
		}
	}
	return out
}

// The wait for idle says in the hub's log what holds it: once when it starts, again when that changes (here at once:
// no rate limit), never on every look, and how long it waited and on whom when it ends. A session is named by its id's
// first characters, its agent, where it runs and why it holds the update; never its title or what it says.
func TestWaitForIdleIsLogged(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	headless := proto.Session{SessionID: "0123456789abcdef", Agent: "claude", Title: "private title", LastText: "private text",
		Cwd: "/home/someone/private", State: proto.StateWorking, Status: proto.StatusWorking}
	_, m, n, calls, logs := idleLogMachine(t, ctx, []proto.Session{headless}, 0)
	eventually(t, 5*time.Second, "the wait logged", func() bool { return len(waitLines(logs)) > 0 })
	waitAskedAgain(t, n, calls)
	lines := waitLines(logs)
	if len(lines) != 1 || !strings.Contains(lines[0], "[box] update to build hub-build waits for idle") ||
		!strings.Contains(lines[0], "1 session") || !strings.Contains(lines[0], "01234567 (claude, node, working)") {
		t.Fatalf("the wait's first lines: %q", lines)
	}

	asking := proto.Session{SessionID: "fedcba9876543210", Agent: "codex", SourceKind: "codex_app_server", State: proto.StateNeedsYou, PendingInteractions: 1}
	n.setRows([]proto.Session{headless, asking})
	eventually(t, 5*time.Second, "the change logged", func() bool { return len(waitLines(logs)) > 1 })
	waitAskedAgain(t, n, calls)
	lines = waitLines(logs)
	if len(lines) != 2 || !strings.Contains(lines[1], "still waits for idle") || !strings.Contains(lines[1], "2 sessions") ||
		!strings.Contains(lines[1], "fedcba98 (codex, codex_app_server, needs you)") {
		t.Fatalf("after the holders changed: %q", lines)
	}

	shutdown()
	eventually(t, 5*time.Second, "the run ended", func() bool {
		deploying, _, _, _ := deployState(m)
		return !deploying
	})
	lines = waitLines(logs)
	if len(lines) != 3 || !strings.Contains(lines[2], "stopped waiting for idle after ") || !strings.Contains(lines[2], "context canceled") ||
		!strings.Contains(lines[2], "01234567 (claude, node, working)") || !strings.Contains(lines[2], "fedcba98") {
		t.Fatalf("after the hub stopped: %q", lines)
	}
	for _, l := range logs.since(0) {
		for _, private := range []string{"private", "0123456789abcdef"} {
			if strings.Contains(l, private) {
				t.Fatalf("the log names %q: %s", private, l)
			}
		}
	}
}

// What holds the wait changes as often as it likes: the log says so at most once every deployIdleLogEvery. The line
// that the machine is idle and the update goes on is written whenever it is.
func TestWaitForIdleLogIsRateLimited(t *testing.T) {
	one := []proto.Session{{SessionID: "aaaa1111", State: proto.StateWorking, Status: proto.StatusWorking}}
	two := []proto.Session{{SessionID: "bbbb2222", Starting: true}}
	_, _, n, calls, logs := idleLogMachine(t, context.Background(), one, time.Hour)
	eventually(t, 5*time.Second, "the wait logged", func() bool { return len(waitLines(logs)) > 0 })
	for range 3 {
		n.setRows(two)
		waitAskedAgain(t, n, calls)
		n.setRows(one)
		waitAskedAgain(t, n, calls)
	}
	if lines := waitLines(logs); len(lines) != 1 {
		t.Fatalf("holders that changed within the hour logged %d lines: %q", len(lines), lines)
	}
	n.setRows(nil)
	eventually(t, 5*time.Second, "the build sent once idle", func() bool { return len(sshCalls(t, calls)) > 0 })
	lines := waitLines(logs)
	if len(lines) != 2 || !strings.Contains(lines[1], "goes on: idle after waiting ") || !strings.Contains(lines[1], "aaaa1111 (claude, node, working)") {
		t.Fatalf("once idle: %q", lines)
	}
}

// A node that judges a restart itself (update_busy) is named as such: it lists no sessions to name.
func TestDescribeHoldersOfANodeThatJudgesItself(t *testing.T) {
	if got := describeHolders(nil); !strings.Contains(got.text, "update_busy") {
		t.Fatalf("no sessions: %q", got.text)
	}
	many := make([]proto.Session, 12)
	for i := range many {
		many[i] = proto.Session{SessionID: fmt.Sprintf("s%02d-session", i), Status: proto.StatusWorking}
	}
	got := describeHolders(many)
	if !strings.HasPrefix(got.text, "12 sessions") || !strings.Contains(got.text, "and 4 more") || strings.Contains(got.text, "s11-sess") {
		t.Fatalf("12 sessions: %q", got.text)
	}
	other := slices.Clone(many)
	other[11].SessionID = "s99-session" // sorts last too: not named either
	if again := describeHolders(other); again.text != got.text || again.key == got.key {
		t.Fatalf("a holder beyond those named: text %q, same key %v", again.text, again.key == got.key)
	}
}
