package agy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

const exitedTestID = "11111111-2222-4333-8444-555555555555"

// Which of the Antigravity companion's rows the node lists offline because their agy CLI exited (#21257): a row the
// companion marks agy_native that is not running, whose presence lock is free, or missing with its folder gone. A held
// lock with no pane the node knows lists any of its rows view only with the reason (#22517). Every other row keeps what
// the companion says, and the lock is only ever read through the probe.
func TestMarkAgyExited(t *testing.T) {
	const id = "agy-" + exitedTestID
	here, gone := t.TempDir(), filepath.Join(t.TempDir(), "removed")
	task := []proto.BackgroundTask{{ID: exitedTestID + "/task-1", Kind: "monitor"}}
	for _, c := range []struct {
		name     string
		row      proto.Session
		native   bool               // the companion's agy_native
		lock     panebind.LockState // what the probe says
		noBrain  bool               // the conversation is not in the node's agy data directory
		offline  bool
		viewOnly bool // listed view only: an agy in a terminal no engine runs has it open
	}{
		{name: "its CLI exited", row: proto.Session{Status: proto.StatusDone, Cwd: here, Background: task}, native: true, lock: panebind.LockFree, offline: true},
		{name: "idle, its CLI exited", row: proto.Session{Status: proto.StatusIdle, Cwd: here}, native: true, lock: panebind.LockFree, offline: true},
		{name: "a state the companion cannot tell, its CLI exited", row: proto.Session{Status: proto.StatusUnknown, Cwd: here}, native: true, lock: panebind.LockFree, offline: true},
		{name: "a CLI holds it", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: panebind.LockHeld, viewOnly: true},
		{name: "a CLI holds it in a folder that is gone", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: panebind.LockHeld, viewOnly: true},
		{name: "a CLI holds one Persona continued", row: proto.Session{Status: proto.StatusIdle, Cwd: here}, lock: panebind.LockHeld, viewOnly: true},
		{name: "a CLI holds one Persona started", row: proto.Session{Status: proto.StatusDone, Cwd: here, StartedByPersona: true}, lock: panebind.LockHeld, viewOnly: true},
		{name: "a CLI holds it while it works", row: proto.Session{Status: proto.StatusWorking, Cwd: here, Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true}}, native: true, lock: panebind.LockHeld, viewOnly: true},
		{name: "a CLI holds it in another data directory", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: panebind.LockHeld, noBrain: true, viewOnly: true},
		{name: "a CLI holds the assistant's", row: proto.Session{Status: proto.StatusDone, Cwd: here, Assistant: true}, native: true, lock: panebind.LockHeld},
		{name: "a CLI holds one starting", row: proto.Session{Status: proto.StatusIdle, Cwd: here, Starting: true}, native: true, lock: panebind.LockHeld},
		{name: "the lock cannot be read", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: panebind.LockUnknown},
		{name: "the lock cannot be read in a folder that is gone", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: panebind.LockUnknown},
		{name: "never in a CLI, its folder there", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: panebind.LockMissing},
		{name: "never in a CLI, its folder gone", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: panebind.LockMissing, offline: true},
		{name: "no folder at all", row: proto.Session{Status: proto.StatusDone}, native: true, lock: panebind.LockMissing},
		{name: "folder gone, in another data directory", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: panebind.LockMissing, noBrain: true},
		{name: "working", row: proto.Session{Status: proto.StatusWorking, Cwd: here}, native: true, lock: panebind.LockFree},
		{name: "waiting on the user", row: proto.Session{Status: proto.StatusBlocked, Cwd: here}, native: true, lock: panebind.LockFree},
		{name: "starting", row: proto.Session{Status: proto.StatusIdle, Cwd: here, Starting: true}, native: true, lock: panebind.LockFree},
		{name: "Persona started it", row: proto.Session{Status: proto.StatusDone, Cwd: here, StartedByPersona: true}, native: true, lock: panebind.LockFree},
		{name: "the assistant's", row: proto.Session{Status: proto.StatusDone, Cwd: here, Assistant: true}, native: true, lock: panebind.LockFree},
		{name: "Persona continued it", row: proto.Session{Status: proto.StatusDone, Cwd: here}, lock: panebind.LockFree},
		{name: "already stopped", row: proto.Session{Status: proto.StatusOffline, Cwd: here}, native: true, lock: panebind.LockFree, offline: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "agy")
			if !c.noBrain {
				if err := os.MkdirAll(filepath.Join(root, "brain", exitedTestID), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var asked []string
			row := c.row
			row.SessionID, row.Agent, row.Title = id, "agy", "Look at the logs"
			companion := map[string]agy.ExitRowSource{
				id: agy.NewExitRowSource(c.native, false, false, nil),
			}
			list := []proto.Session{row}
			agy.ProjectExits(
				list,
				companion,
				root,
				true,
				nil,
				func(sid string) (string, bool) { return strings.CutPrefix(sid, "agy-") },
				func(string) string { return root },
				func(paths []string) []panebind.LockState {
					asked = append(asked, paths...)
					return slices.Repeat([]panebind.LockState{c.lock}, len(paths))
				},
				nil,
				func(string) bool { return false },
				func(string) bool { return false },
				func(string) bool { return false },
				func() agy.ExitProcessSnapshot { return agy.NewExitProcessSnapshot(true, false, false) },
				func(_, _ string) agy.ExitTranscriptCheck {
					if len(c.row.Background) > 0 {
						return agy.NewExitTranscriptCheck(true, true, 3, 1)
					}
					return agy.NewExitTranscriptCheck(false, false, 0, 0)
				},
			)
			if got := list[0].Status == proto.StatusOffline; got != c.offline {
				t.Fatalf("offline %v (%s), want %v", got, list[0].Status, c.offline)
			}
			if got := list[0].ReadOnlyReason == proto.ReadOnlyAgyTerminal; got != c.viewOnly {
				t.Fatalf("view only %v (%q), want %v", got, list[0].ReadOnlyReason, c.viewOnly)
			}
			if caps := list[0].Capabilities; c.viewOnly && (caps == nil || !caps.Read || caps.Send || caps.Interrupt) {
				t.Fatalf("a view-only row's capabilities: %+v", caps)
			} else if !c.viewOnly && caps != c.row.Capabilities {
				t.Fatalf("capabilities changed: %+v", caps)
			}
			if c.row.Capabilities != nil && !c.row.Capabilities.Send {
				t.Fatal("the companion's own row was changed")
			}
			if c.offline && c.row.Status != proto.StatusOffline && (list[0].Background != nil || list[0].Capabilities != nil) {
				t.Fatalf("an exited row keeps %+v, capabilities %+v", list[0].Background, list[0].Capabilities)
			}
			for _, p := range asked {
				if want := filepath.Join(root, "presence", exitedTestID+".lock"); p != want {
					t.Fatalf("probed %s, want %s", p, want)
				}
			}
		})
	}
}

func TestClassifyExitProcesses(t *testing.T) {
	ctx := t.Context()
	if got := agy.ClassifyExitProcesses(ctx, nil, errors.New("boom"), nil); got.Complete() {
		t.Fatalf("list error must fail closed: %+v", got)
	}
	if got := agy.ClassifyExitProcesses(ctx, []agy.ExitProcess{agy.NewExitProcess(42, "AGY.EXE", false)}, nil, func(int) bool { return false }); !got.Complete() || !got.External() {
		t.Fatalf("external AGY.EXE = %+v, want complete+external", got)
	}
	if got := agy.ClassifyExitProcesses(ctx, []agy.ExitProcess{agy.NewExitProcess(42, "agy", true)}, nil, func(int) bool { return true }); !got.Complete() || got.External() || !got.ACP() {
		t.Fatalf("node-owned ACP = %+v, want complete+acp", got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got := agy.ClassifyExitProcesses(cancelled, []agy.ExitProcess{agy.NewExitProcess(42, "agy", true)}, nil, func(int) bool { return true }); got.Complete() {
		t.Fatalf("cancelled context must not complete: %+v", got)
	}
}
