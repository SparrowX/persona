package nodekit

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// testProcess is a process that runs until the test ends.
func testProcess(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

func TestSessionProcesses(t *testing.T) {
	parent, child, other := testProcess(t), testProcess(t), testProcess(t)
	runs, not := proto.Session{SessionID: "s", Status: proto.StatusIdle}, proto.Session{SessionID: "s", Status: proto.StatusOffline}
	second := proto.Session{SessionID: "s2", Status: proto.StatusWorking}
	of := func(line ...int) RuntimeProcess { return NewRuntimeProcess(line) }
	pi := of(parent)
	type list struct {
		p    RuntimeProcess
		own  bool
		rows []proto.Session
	}
	for _, c := range []struct {
		name  string
		lists []list
		kept  string
		pid   int
		alone bool
	}{
		{"none listed", nil, "", 0, false},
		{"a terminal's own", []list{{pi, true, []proto.Session{runs}}}, "", parent, true},
		{"one of several", []list{{pi, true, []proto.Session{runs, second}}}, "", parent, false},
		{"in a process of many", []list{{pi, false, []proto.Session{runs}}}, "", parent, false},
		{"listed by a command's runtime", []list{{pi, true, []proto.Session{runs}}, {of(child, other, parent), false, []proto.Session{runs, second}}}, "", parent, true},
		{"moved to another process", []list{{pi, true, []proto.Session{runs}}, {of(other), false, []proto.Session{runs}}}, "", other, false},
		{"known elsewhere, not running there", []list{{pi, true, []proto.Session{runs}}, {of(other), false, []proto.Session{not}}}, "", parent, true},
		{"not running", []list{{pi, false, []proto.Session{not}}}, "", 0, false},
		{"not running, then listed by a command's runtime", []list{{pi, false, []proto.Session{not}}, {of(child, parent), false, []proto.Session{runs}}}, "", parent, false},
		{"listed no more", []list{{pi, true, []proto.Session{runs}}, {pi, true, []proto.Session{second}}}, "", 0, false},
		{"in the place of one that had listed none", []list{{of(child, parent).InPlaceOf(pi, "pi", "pi-1"), false, []proto.Session{runs}}}, "", parent, true},
		{"in the place of a program that is no parent", []list{{of(child, other).InPlaceOf(pi, "pi", "pi-1"), false, []proto.Session{runs}}}, "", child, false},
		{"kept from before", nil, visitorProcess(parent, true), parent, true},
		{"kept from before, its runtime runs it no more", []list{{pi, true, []proto.Session{second}}}, visitorProcess(parent, true), 0, false},
		{"kept from before, listed by a command's runtime", []list{{of(child, parent), false, []proto.Session{runs}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, listed in the place of a command's runtime", []list{{of(child, other, parent).InPlaceOf(of(other, parent), "pi", "pi-1"), false, []proto.Session{runs}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, moved since", []list{{of(other), false, []proto.Session{runs}}}, visitorProcess(parent, true), other, false},
		{"kept from before, listed elsewhere as not running", []list{{of(other), false, []proto.Session{not}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, listed elsewhere as not running, then by its own", []list{{of(other), false, []proto.Session{not}}, {pi, true, []proto.Session{runs}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, listed elsewhere as not running, its runtime runs it no more", []list{{of(other), false, []proto.Session{not}}, {pi, true, []proto.Session{second}}}, visitorProcess(parent, true), 0, false},
		{"a process the system does not tell", []list{{of(0), false, []proto.Session{runs}}, {RuntimeProcess{}, false, []proto.Session{runs}}}, "", 0, false},
	} {
		var s SessionProcesses
		for _, l := range c.lists {
			s.List(l.p, l.own, listOf(l.rows))
		}
		for range 2 { // asked again, it says the same
			if pid, alone := VisitorProcessRunning(s.Where("s", c.kept)); pid != c.pid || alone != c.alone {
				t.Errorf("%s: in %d, alone %v, want %d, %v", c.name, pid, alone, c.pid, c.alone)
			}
		}
	}
}

func TestSessionProcessThatHasEnded(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	next := testProcess(t)
	var s SessionProcesses
	rows := []proto.Session{{SessionID: "s", Status: proto.StatusIdle}}
	s.List(NewRuntimeProcess([]int{cmd.Process.Pid, os.Getpid()}), true, listOf(rows))
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if kept := s.Where("s", ""); kept != "" {
		t.Errorf("runs in %q, which ended", kept)
	}
	s.List(NewRuntimeProcess([]int{next, cmd.Process.Pid}), true, listOf(rows))
	if pid, _ := VisitorProcessRunning(s.Where("s", "")); pid != next {
		t.Errorf("runs in %s, want %s", strconv.Itoa(pid), strconv.Itoa(next))
	}
}

func listOf(rows []proto.Session) func(add func([]proto.Session)) {
	return func(add func([]proto.Session)) { add(rows) }
}

// What is recorded of a process goes once that has ended, and does not stand before one kept from before that runs.
func TestSessionProcessesOfThoseThatEndedGo(t *testing.T) {
	start := func() *exec.Cmd {
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Skip(err)
		}
		return cmd
	}
	end := func(cmd *exec.Cmd) { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	row := func(id string) func(func([]proto.Session)) {
		return listOf([]proto.Session{{SessionID: id, Status: proto.StatusWorking}})
	}
	lasting := testProcess(t)
	var s SessionProcesses
	s.List(NewRuntimeProcess([]int{lasting}), true, row("lasting"))
	for i := range 10 {
		cmd := start()
		s.List(NewRuntimeProcess([]int{cmd.Process.Pid}), true, row(strconv.Itoa(i)))
		end(cmd)
	}
	s.List(NewRuntimeProcess([]int{testProcess(t)}), true, row("last"))
	if len(s.at) != 2 || len(s.heard) != 2 {
		t.Errorf("keeps %d sessions of %d processes, want those of the 2 that run", len(s.at), len(s.heard))
	}
	if pid, _ := VisitorProcessRunning(s.Where("lasting", "")); pid != lasting {
		t.Errorf("the one that runs is in %d, want %d", pid, lasting)
	}
	cmd := start()
	s.List(NewRuntimeProcess([]int{cmd.Process.Pid}), true, row("moved"))
	end(cmd)
	before := visitorProcess(testProcess(t), true)
	if got := s.Where("moved", before); got != before {
		t.Errorf("in %q, want the one kept from before that runs, %q", got, before)
	}
}

// A session asked for is recorded before it is listed; one that nothing tells of again does not count for good.
func TestSessionProcessOfOneThatStarts(t *testing.T) {
	bridge, parent, now := NewRuntimeProcess([]int{testProcess(t), os.Getpid()}), testProcess(t), time.Now()
	s := SessionProcesses{now: func() time.Time { return now }}
	in := func(session string) int {
		pid, _ := VisitorProcessRunning(s.Where(session, ""))
		return pid
	}
	rows, others := listOf([]proto.Session{{SessionID: "s", Status: proto.StatusIdle}}), listOf([]proto.Session{{SessionID: "other", Status: proto.StatusIdle}})
	check := func(when string, want int) {
		t.Helper()
		if got := in("s"); got != want {
			t.Errorf("%s: in %d, want %d", when, got, want)
		}
	}
	if s.Start(RuntimeProcess{}, "s") || s.Start(NewRuntimeProcess([]int{0}), "s") {
		t.Error("starts where nothing tells")
	}
	s.Start(bridge, "s")
	check("asked for", bridge.line[0])
	s.List(bridge, false, others)
	check("after a list from before", bridge.line[0])
	s.NotStarted("s")
	check("not started", 0)
	s.Start(bridge, "s")
	s.List(bridge, false, rows)
	s.NotStarted("s")
	now = now.Add(unlistedFor)
	check("listed", bridge.line[0])
	s.List(bridge, false, others)
	check("listed no more", 0)
	s.Start(bridge, "s")
	now = now.Add(unlistedFor)
	s.List(bridge, false, others)
	check("never told of", 0)
	s.Start(bridge, "s")
	now = now.Add(unlistedFor)
	check("never told of, nor anything else listed", 0)
	s.Start(NewRuntimeProcess([]int{testProcess(t), parent}).InPlaceOf(NewRuntimeProcess([]int{parent}), "kiro", "kiro"), "s")
	check("asked of one that a command of another started", parent)
}

// A process that a runtime runs one session in is that session's until it exits, and no longer.
func TestSessionsOwnProcess(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	runtime, own, elsewhere := testProcess(t), testProcess(t), testProcess(t)
	line := func(pid int) []int {
		if pid == elsewhere {
			return []int{pid, 1}
		}
		return []int{pid, runtime, 1}
	}
	var s SessionProcesses
	check := func(when string, pid int, want string) {
		t.Helper()
		if session, by := s.OwnerOf(pid); session != want || (by == runtime) != (want != "") {
			t.Errorf("%s: %d is of %q, told by %d, want %q", when, pid, session, by, want)
		}
	}
	s.Own(runtime, map[int]string{cmd.Process.Pid: "visitor", own: "owner", elsewhere: "not below it", runtime: "itself"}, line)
	check("told", cmd.Process.Pid, "visitor")
	check("told", own, "owner")
	check("told of a process elsewhere", elsewhere, "")
	check("told of itself", runtime, "")
	s.Own(runtime, map[int]string{cmd.Process.Pid: "owner"}, line)
	check("told otherwise", cmd.Process.Pid, "visitor")
	s.Own(runtime, nil, line)
	check("told no more", cmd.Process.Pid, "visitor")
	reused := s.own[cmd.Process.Pid]
	_, rest, _ := strings.Cut(reused.kept, " ")
	reused.kept = strconv.Itoa(own) + " " + rest + "0" // as if own had taken the id of the one that ended
	s.own[own] = reused
	check("another process has its id by then", own, "")
	s.Own(runtime, map[int]string{own: "owner"}, line)
	check("another process has its id, told since", own, "owner")
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	check("ended", cmd.Process.Pid, "")
	s.Own(runtime, nil, line)
	if len(s.own) != 1 {
		t.Errorf("keeps %d, of which one runs", len(s.own))
	}
}

// What a start made under another id counts as the visitor's for as long as its process runs, until the session it
// answered with is listed as theirs, or it was stopped.
func TestSessionProcessOfAStartAnsweredAsAnother(t *testing.T) {
	now := time.Now()
	others, answered := listOf([]proto.Session{{SessionID: "other", Status: proto.StatusIdle}}), listOf([]proto.Session{{SessionID: "answered", Status: proto.StatusIdle}})
	for _, c := range []struct {
		name           string
		theirs         bool
		then           func(s *SessionProcesses, bridge RuntimeProcess)
		counts, astray bool
	}{
		{"for long", true, func(*SessionProcesses, RuntimeProcess) {}, true, false},
		{"for long, of someone's perhaps", false, func(*SessionProcesses, RuntimeProcess) {}, true, true},
		{"after lists without it", true, func(s *SessionProcesses, b RuntimeProcess) { s.List(b, false, others) }, true, false},
		{"listed", true, func(s *SessionProcesses, b RuntimeProcess) { s.List(b, false, answered) }, false, false},
		{"listed, of someone's perhaps", false, func(s *SessionProcesses, b RuntimeProcess) { s.List(b, false, answered) }, true, true},
		{"stopped", true, func(s *SessionProcesses, _ RuntimeProcess) { s.Stopped("s") }, false, false},
		{"asked for again, and refused", true, func(s *SessionProcesses, b RuntimeProcess) { s.Start(b, "s"); s.NotStarted("s") }, true, false},
	} {
		pid := testProcess(t)
		bridge, s := NewRuntimeProcess([]int{pid, os.Getpid()}), SessionProcesses{now: func() time.Time { return now }}
		s.Start(bridge, "s")
		s.Astray("s", "answered", c.theirs)
		if in, _ := VisitorProcessRunning(s.Where("s", "")); in != pid {
			t.Errorf("%s: at first in %d", c.name, in)
		}
		c.then(&s, bridge)
		now = now.Add(24 * time.Hour)
		if in, _ := VisitorProcessRunning(s.Where("s", "")); (in == pid) != c.counts {
			t.Errorf("%s: a day later in %d", c.name, in)
		}
		if got := s.StrayOf("answered"); (got == "s") != c.astray {
			t.Errorf("%s: the session it answered with stands for %q", c.name, got)
		}
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	var s SessionProcesses
	s.Astray("unknown", "answered", true)
	s.Start(NewRuntimeProcess([]int{cmd.Process.Pid, os.Getpid()}), "s")
	s.Astray("s", "answered", true)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if in := s.Where("s", "") + s.Where("unknown", ""); in != "" {
		t.Errorf("in %q, which ended", in)
	}
}

func TestStartsUnderWay(t *testing.T) {
	var u StartsUnderWay
	check := func(when string, want ...bool) {
		t.Helper()
		if got := []bool{u.MayBe("kiro", "a"), u.MayBe("hermes", "a"), u.MayBe("kiro", "b")}; !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", when, got, want)
		}
	}
	check("with none", false, false, false)
	one, two := u.Begin("kiro", "a"), u.Begin("kiro", "a")
	check("one named, on either", true, true, false)
	one()
	check("asked twice, answered once", true, true, false)
	two()
	unnamed := u.Begin("kiro", "")
	check("one its runtime names", true, false, true)
	unnamed()
	check("all answered", false, false, false)
}
