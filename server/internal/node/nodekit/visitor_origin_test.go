package nodekit

import (
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestVisitorProcessesOf(t *testing.T) {
	v := VisitorProcesses{}
	v.Add(10, "terminal", true)
	v.Add(20, "web", false)
	v.Add(20, "web-2", false)
	for _, c := range []struct {
		line    []int
		session string
		unsure  []string
	}{
		{nil, "", nil},
		{[]int{3, 4}, "", nil},
		{[]int{3, 10, 4}, "terminal", nil},
		{[]int{3, 20, 4}, "", []string{"web", "web-2"}},
		{[]int{3, 20, 10}, "terminal", nil}, // pi-web started from the visitor's own Pi
	} {
		if session, unsure := v.Of(c.line); session != c.session || !slices.Equal(unsure, c.unsure) {
			t.Errorf("%v: %q %q, want %q %q", c.line, session, unsure, c.session, c.unsure)
		}
	}
}

func TestVisitorProcessEndsWithItsProcess(t *testing.T) {
	if pid, alone := VisitorProcessRunning(visitorProcess(os.Getpid(), true)); pid != os.Getpid() || !alone {
		t.Fatalf("this process: %d %v", pid, alone)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := visitorProcess(cmd.Process.Pid, false)
	_ = cmd.Wait()
	for _, p := range []string{p, "", "nonsense", visitorProcess(0, true), "1 true linux:1"} {
		if pid, _ := VisitorProcessRunning(p); pid != 0 {
			t.Errorf("%q runs as %d", p, pid)
		}
	}
}

// notes is a visitor's session's record and where the session runs, with NoteVisitorProcesses between them.
type notes struct {
	one, record sync.Mutex
	kept, runs  string
	asked       func() // before the note goes on with where the session runs
	t           *testing.T
}

func (n *notes) note() {
	NoteVisitorProcesses(&n.one, func() map[string]string {
		n.record.Lock()
		defer n.record.Unlock()
		return map[string]string{"visitor": n.kept}
	}, func(_ string, change func(*string) bool) bool {
		n.record.Lock()
		defer n.record.Unlock()
		return change(&n.kept)
	}, func(r *string) *string { return r }, func(string, string) string {
		if !n.record.TryLock() {
			n.t.Error("the runtimes are asked while the records are held")
			return n.runs
		}
		runs, asked := n.runs, n.asked
		n.asked = nil
		n.record.Unlock()
		if asked != nil {
			asked()
		}
		return runs
	})
}

func (n *notes) set(kept, runs string) {
	n.record.Lock()
	defer n.record.Unlock()
	n.kept, n.runs = kept, runs
}

// Where a visitor's session runs is kept as last listed, however two notes, or a note and another change, meet.
func TestVisitorProcessIsKeptAsLastListed(t *testing.T) {
	n := &notes{kept: "1", runs: "2", t: t}
	if n.note(); n.kept != "2" {
		t.Errorf("kept as %q", n.kept)
	}
	for _, c := range []struct{ kept, runs, next string }{{"", "1", ""}, {"1", "", "1"}, {"1", "2", "3"}} { // listed again while a note is on its way
		n.kept, n.runs = c.kept, c.runs
		second := make(chan struct{})
		n.asked = func() {
			n.set(c.kept, c.next)
			go func() { defer close(second); n.note() }()
			select {
			case <-second:
				t.Error("two notes at a time")
			case <-time.After(50 * time.Millisecond):
			}
		}
		n.note()
		<-second
		if n.kept != c.next {
			t.Errorf("%+v: kept as %q", c, n.kept)
		}
	}
	n.kept, n.runs = "1", ""
	n.asked = func() { n.set("4", "") }
	if n.note(); n.kept != "4" {
		t.Errorf("what was kept since the record was read is now %q", n.kept)
	}
}

func TestOwnPi(t *testing.T) {
	for _, c := range []struct {
		agent, runtime string
		want           bool
	}{
		{"pi", "pi-4242", true}, {"pi", "pi", true}, {"", "pi", true},
		{"pi", "pi-web", false}, {"pi", "pi-files", false}, {"", "pi-web", false}, {"", "pi-4242", false}, {"claude", "pi", false}, {"", "kiro", false}, {"", "", false},
	} {
		if got := OwnPi(c.agent, c.runtime); got != c.want {
			t.Errorf("agent %q of runtime %q: %v", c.agent, c.runtime, got)
		}
	}
}
