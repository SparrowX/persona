package assistant

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHoldDeps is a mutex-guarded HoldDeps for the hold core tests. Every map
// access goes through Lock/Unlock, mirroring the node root's n.mu.
type fakeHoldDeps struct {
	mu sync.Mutex

	holds        map[string]HoldRecord
	liveMark     *proto.ModelRecovery
	coldMark     *proto.ModelRecovery
	coldLauncher string
	coldOK       bool
}

func (d *fakeHoldDeps) Lock()   { d.mu.Lock() }
func (d *fakeHoldDeps) Unlock() { d.mu.Unlock() }

func (d *fakeHoldDeps) Hold(id string) (HoldRecord, bool) {
	h, ok := d.holds[id]
	return h, ok
}

func (d *fakeHoldDeps) PutHold(id string, rec HoldRecord) { d.holds[id] = rec }
func (d *fakeHoldDeps) DeleteHold(id string)              { delete(d.holds, id) }

func (d *fakeHoldDeps) RecoveryMark(string) *proto.ModelRecovery { return d.liveMark }

func (d *fakeHoldDeps) ColdState(string) (launcher, model, effort, fingerprint string, marker *proto.ModelRecovery, ok bool) {
	return d.coldLauncher, "", "", "", d.coldMark, d.coldOK
}

func (d *fakeHoldDeps) ClearModelRecovery(string) {}
func (d *fakeHoldDeps) Unavailable() map[string]time.Time {
	return nil
}
func (d *fakeHoldDeps) OneMillionSuffix() string { return "" }

// After a cold restart the live recovery map is empty but the marker survives
// in persisted session state; HeldExecution must reconstruct the explicit
// choice from that marker. The live marker keeps precedence when present.
func TestHeldExecutionUsesPersistedRecoveryMarker(t *testing.T) {
	marker := &proto.ModelRecovery{From: "primary-model", To: "fallback-model"}
	d := &fakeHoldDeps{coldMark: marker, coldLauncher: "claude", coldOK: true}

	// An explicit model choice differs from the marker's original model.
	exec, _, held := HeldExecution(d, "id", "claude", modelswitch.Execution{Model: "explicit-model", Fingerprint: "fp"}, nil)
	if held {
		t.Fatal("a recovery marker without a hold must not select the fallback record")
	}
	if !exec.NewModelChoice {
		t.Fatalf("persisted ModelRecovery was ignored after restart: %+v", exec)
	}

	// Asking for the marker's own original model is not a new choice.
	same, _, _ := HeldExecution(d, "id", "claude", modelswitch.Execution{Model: "primary-model", Fingerprint: "fp"}, nil)
	if same.NewModelChoice {
		t.Fatalf("the original model was reported as a new choice: %+v", same)
	}

	// The live in-memory marker takes precedence over the persisted one.
	d.liveMark = &proto.ModelRecovery{From: "live-model", To: "live-to"}
	live, _, _ := HeldExecution(d, "id", "claude", modelswitch.Execution{Model: "live-model", Fingerprint: "fp"}, nil)
	if live.NewModelChoice {
		t.Fatalf("the live marker must win over the persisted marker: %+v", live)
	}
	other, _, _ := HeldExecution(d, "id", "claude", modelswitch.Execution{Model: "explicit-model", Fingerprint: "fp"}, nil)
	if !other.NewModelChoice {
		t.Fatalf("an explicit choice must still be detected against the live marker: %+v", other)
	}
}

// The persisted session launcher belongs to the state snapshot, not to the
// request handling this send. A cold restart that switches launcher (state
// "claude", request "codex") must be a new choice so the old recovery chain
// cannot override the request via marker.To.
func TestHeldExecutionColdLauncherChangeIsNewChoice(t *testing.T) {
	marker := &proto.ModelRecovery{From: "primary-model", To: "fallback-model"}
	d := &fakeHoldDeps{coldMark: marker, coldLauncher: "claude", coldOK: true}

	// Same model identity as the marker's original, but the request arrives on another launcher.
	changed, _, held := HeldExecution(d, "id", "codex", modelswitch.Execution{Model: "primary-model", Fingerprint: "fp"}, nil)
	if held {
		t.Fatal("a recovery marker without a hold must not select the fallback record")
	}
	if !changed.NewModelChoice {
		t.Fatalf("a launcher change after a cold restart was classified as the old chain: %+v", changed)
	}

	// The same launcher with the original model is not a new choice.
	same, _, _ := HeldExecution(d, "id", "claude", modelswitch.Execution{Model: "primary-model", Fingerprint: "fp"}, nil)
	if same.NewModelChoice {
		t.Fatalf("the same launcher was reported as a new choice: %+v", same)
	}
}

// The node's rich fallback record is projected through projectHeld while the
// hold lock is held. The callback must run inside the critical section and
// remain race-free under concurrent hold replacement and deletion.
func TestHeldExecutionProjectsHeldRecordUnderLock(t *testing.T) {
	from := modelswitch.Execution{Model: "primary-model", Fingerprint: "fp"}
	to := modelswitch.Execution{Model: "fallback-model", Fingerprint: "fp"}
	rec := NewHoldRecord("claude", from, to, time.Now(), time.Now().Add(HoldDuration))
	d := &fakeHoldDeps{holds: map[string]HoldRecord{"id": rec}}

	calls := 0
	callbackSawLock := false
	exec, _, held := HeldExecution(d, "id", "claude", from, func() {
		calls++
		// TryLock fails while HeldExecution holds d.Lock(); acquiring it here
		// means the projection escaped the critical section.
		if d.mu.TryLock() {
			d.mu.Unlock()
			t.Error("projection callback ran without the hold lock")
			return
		}
		callbackSawLock = true
		_ = d.holds["id"].To()
	})
	if !held || calls != 1 || !callbackSawLock {
		t.Fatalf("held=%v calls=%d locked=%v", held, calls, callbackSawLock)
	}
	if exec.Model != "fallback-model" {
		t.Fatalf("the held execution was not the fallback: %+v", exec)
	}

	// Concurrent readers project the record while writers replace/delete it.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				_, _, _ = HeldExecution(d, "id", "claude", from, func() {
					_ = d.holds["id"].To()
				})
			}
		}()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 800 {
				d.Lock()
				d.PutHold("id", rec)
				d.Unlock()
				d.Lock()
				d.DeleteHold("id")
				d.Unlock()
			}
		}()
	}
	wg.Wait()
}
