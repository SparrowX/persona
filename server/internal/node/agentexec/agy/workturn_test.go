package agy

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkTurnSendLatchesWorkingAndOwner(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tr := &WorkTurn{}
	seq := tr.BeginCall("session.send")
	if tr.InFlight != 1 || seq != 1 {
		t.Fatalf("begin: inFlight=%d seq=%d", tr.InFlight, seq)
	}
	tr.Finish("session.send", seq, nil, false, 7, true, now)
	if tr.InFlight != 0 || !tr.Active || !tr.SawWorking || tr.OwnerSerial != 7 || tr.Cancelled {
		t.Fatalf("send finish state wrong: %+v", tr)
	}
	if !tr.IsActive(7, now.Add(time.Minute), time.Minute) {
		t.Fatal("working turn must stay active")
	}
}

func TestWorkTurnInterruptCancelSettlesOnStatus(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tr := &WorkTurn{Active: true, SawWorking: true, OwnerSerial: 3}
	seq := tr.BeginCall("session.interrupt")
	// Acknowledged cancel not settled: stays active and cancelled.
	tr.Finish("session.interrupt", seq, nil, false, 3, true, now)
	if !tr.Cancelled || !tr.Active {
		t.Fatalf("acknowledged cancel must remain active: %+v", tr)
	}
	// Still working: the cancel owns the turn.
	tr.Observe(proto.StatusWorking, true, now.Add(time.Second), time.Minute)
	if !tr.Active || !tr.Cancelled {
		t.Fatalf("working status must keep cancelling turn: %+v", tr)
	}
	// A non-working status ends it.
	tr.Observe(proto.StatusIdle, true, now.Add(2*time.Second), time.Minute)
	if tr.Active || tr.Cancelled || tr.SawWorking {
		t.Fatalf("idle status must end cancelled turn: %+v", tr)
	}
}

func TestWorkTurnSupersededInterruptDoesNotClear(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tr := &WorkTurn{Active: true, OwnerSerial: 1}
	old := tr.BeginCall("session.interrupt")
	tr.BeginCall("session.send") // newer call supersedes the interrupt seq
	tr.Finish("session.interrupt", old, nil, true, 1, false, now)
	if !tr.Active {
		t.Fatal("a settled stale interrupt must not clear a superseded turn")
	}
}

func TestWorkTurnFastTurnExpiresBeforeWorkingLatch(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tr := &WorkTurn{Active: true, EndedAt: now}
	// Beyond the settle window, no in-flight and never saw working: expire.
	tr.Observe(proto.StatusWorking, true, now.Add(2*time.Minute), time.Minute)
	if tr.Active || tr.SawWorking {
		t.Fatalf("expired fast turn must not latch external working status: %+v", tr)
	}
}

func TestWorkTurnFinishErrorKeepsInFlightCountDown(t *testing.T) {
	tr := &WorkTurn{}
	seq := tr.BeginCall("session.fork")
	tr.Finish("session.fork", seq, errors.New("boom"), false, 1, false, time.Now())
	if tr.InFlight != 0 {
		t.Fatalf("failed call must still release in-flight: %+v", tr)
	}
}

func TestPruneWorkDeletesOnlyOldFinishedTurns(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	work := map[string]*WorkTurn{
		"old":  {EndedAt: now.Add(-2 * time.Hour)},
		"new":  {EndedAt: now.Add(-time.Minute)},
		"busy": {InFlight: 1, EndedAt: now.Add(-3 * time.Hour)},
	}
	PruneWork(work, now, 30*time.Minute, time.Minute, 1)
	if _, ok := work["old"]; ok {
		t.Fatal("old finished turn must be pruned")
	}
	if _, ok := work["new"]; !ok {
		t.Fatal("recent turn must be retained")
	}
	if _, ok := work["busy"]; !ok {
		t.Fatal("in-flight turn must be retained")
	}
}
