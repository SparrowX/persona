//go:build linux

package agy_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

func lockPresenceFile(t *testing.T, root, conv string) func() {
	t.Helper()
	path := filepath.Join(root, "presence", conv+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	unlock := func() { _ = f.Close() }
	t.Cleanup(unlock)
	return unlock
}

func TestAgyExitedLinuxProcLocksProjection(t *testing.T) {
	if _, err := os.ReadFile(panebind.DefaultProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}
	root := filepath.Join(t.TempDir(), "agy")
	project := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	removed := filepath.Join(t.TempDir(), "removed")
	const (
		leftID = "aaaaaaaa-0000-4000-8000-000000000001"
		heldID = "aaaaaaaa-0000-4000-8000-000000000002"
		goneID = "aaaaaaaa-0000-4000-8000-000000000004"
	)
	for _, id := range []string{leftID, heldID, goneID} {
		if err := os.MkdirAll(filepath.Join(root, "brain", id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lockPresenceFile(t, root, leftID)()
	lockPresenceFile(t, root, heldID)

	list := []proto.Session{
		{SessionID: "agy-" + leftID, Agent: "agy", Status: proto.StatusDone, Cwd: project},
		{SessionID: "agy-" + heldID, Agent: "agy", Status: proto.StatusDone, Cwd: project},
		{SessionID: "agy-" + goneID, Agent: "agy", Status: proto.StatusDone, Cwd: removed},
	}
	companion := map[string]agy.ExitRowSource{
		"agy-" + leftID: agy.NewExitRowSource(true, false, false, nil),
		"agy-" + heldID: agy.NewExitRowSource(true, false, false, nil),
		"agy-" + goneID: agy.NewExitRowSource(true, false, false, nil),
	}
	agy.ProjectExits(
		list,
		companion,
		root,
		true,
		nil,
		func(sid string) (string, bool) { return strings.CutPrefix(sid, "agy-") },
		func(string) string { return root },
		panebind.PresenceLockStates,
		nil,
		func(string) bool { return false },
		func(string) bool { return false },
		func(string) bool { return false },
		func() agy.ExitProcessSnapshot { return agy.NewExitProcessSnapshot(true, false, false) },
		nil,
	)
	if list[0].Status != proto.StatusOffline {
		t.Fatalf("left lock status = %q, want offline", list[0].Status)
	}
	if list[1].Status != proto.StatusDone || list[1].ReadOnlyReason != proto.ReadOnlyAgyTerminal {
		t.Fatalf("held lock row = status=%q readOnly=%q", list[1].Status, list[1].ReadOnlyReason)
	}
	if list[2].Status != proto.StatusOffline {
		t.Fatalf("removed folder status = %q, want offline", list[2].Status)
	}
}
