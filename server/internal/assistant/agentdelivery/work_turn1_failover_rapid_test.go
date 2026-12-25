package agentdelivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// failoverStateMachine drives the real RunWorkTurn1Failover, PersistWorkTurn1Failover,
// RevertWorkTurn1Failover, HasWorkTurn1FailoverDone, and WorkTurn1PendingEntryState
// transitions under randomized owner activity, mid-flight races, partial DB failures,
// rollback failures, and restarts — mirroring production's exact commit order (PlanTask
// patch first, then SessionWork persist, reverting PlanTask on SessionWork failure).
type failoverStateMachine struct {
	now    time.Time
	turnAt time.Time

	// Simulated durable store (survives RestartProcess).
	dbWorks    map[[2]string]db.SessionWork
	planRecord *assistantwire.PlanTurn1Failover

	// Simulated in-memory Service state (wiped on RestartProcess).
	memWorks map[[2]string]*db.SessionWork
	agents   [][2]string

	// Live session / owner-activity state.
	machineOnline bool
	todoOpen      bool
	status        string
	queued        []string
	undelivered   *[]proto.UndeliveredMessage
	pendingIx     int
	hubPendingIx  bool
	liveTurnAt    time.Time

	// Invariant telemetry counters.
	totalRetires        int
	totalLaunches       int
	ownerInterrupted    int
	launchWithoutRetire int
	rollbackFailed      bool
	burnedWithoutRetire bool
}

func newFailoverStateMachine() *failoverStateMachine {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	return &failoverStateMachine{
		now:           base,
		turnAt:        base,
		liveTurnAt:    base,
		dbWorks:       map[[2]string]db.SessionWork{},
		memWorks:      map[[2]string]*db.SessionWork{},
		agents:        [][2]string{{"box", "old-1"}},
		machineOnline: true,
		todoOpen:      true,
		status:        proto.StatusDone,
	}
}

func (m *failoverStateMachine) ownerGuardAllow() bool {
	if !m.machineOnline || !m.todoOpen {
		return false
	}
	if m.status != proto.StatusDone && m.status != proto.StatusIdle {
		return false
	}
	if !SameTurn(m.liveTurnAt, m.turnAt) {
		return false
	}
	if len(m.queued) > 0 || m.pendingIx > 0 || m.hubPendingIx {
		return false
	}
	if m.undelivered != nil {
		for _, u := range *m.undelivered {
			if !u.Reason.Valid() || u.State == proto.UndeliveredWaiting {
				return false
			}
		}
	}
	return true
}

func (m *failoverStateMachine) alreadyDone() bool {
	if m.planRecord != nil {
		return true
	}
	return HasWorkTurn1FailoverDone(m.memWorks, "box", "old-1", m.agents)
}

func (m *failoverStateMachine) injectOwnerActivity(kind int) {
	switch kind {
	case 0:
		m.queued = append(m.queued, "owner follow-up")
	case 1:
		m.status = proto.StatusWorking
		m.liveTurnAt = m.liveTurnAt.Add(5 * time.Second)
	case 2:
		m.pendingIx++
	case 3:
		m.hubPendingIx = true
	case 4:
		m.machineOnline = false
	case 5:
		m.todoOpen = false
	case 6:
		held := []proto.UndeliveredMessage{{ID: "u-held", Text: "wait", State: proto.UndeliveredWaiting}}
		m.undelivered = &held
	}
}

func (m *failoverStateMachine) OwnerQueuesInput(t *rapid.T) {
	m.queued = append(m.queued, "hold on")
}

func (m *failoverStateMachine) OwnerClearsQueue(t *rapid.T) {
	m.queued = nil
	m.undelivered = nil
}

func (m *failoverStateMachine) OwnerSendsUndeliveredInput(t *rapid.T) {
	held := []proto.UndeliveredMessage{{ID: "u-held", Text: "hold on", State: proto.UndeliveredWaiting}}
	m.undelivered = &held
}

func (m *failoverStateMachine) OwnerStartsNewTurn(t *rapid.T) {
	m.status = proto.StatusWorking
	m.liveTurnAt = m.liveTurnAt.Add(5 * time.Second)
}

func (m *failoverStateMachine) OwnerOpensPendingInteraction(t *rapid.T) {
	if rapid.Bool().Draw(t, "hubSide") {
		m.hubPendingIx = true
	} else {
		m.pendingIx++
	}
}

func (m *failoverStateMachine) OwnerResolvesPendingInteraction(t *rapid.T) {
	m.pendingIx = 0
	m.hubPendingIx = false
}

func (m *failoverStateMachine) ToggleMachineOnline(t *rapid.T) {
	m.machineOnline = !m.machineOnline
}

func (m *failoverStateMachine) CloseTodo(t *rapid.T) {
	m.todoOpen = false
}

func (m *failoverStateMachine) RestartProcess(t *rapid.T) {
	// Wipe in-memory map and reload strictly from durable DB rows.
	m.memWorks = map[[2]string]*db.SessionWork{}
	for k, v := range m.dbWorks {
		cp := v
		m.memWorks[k] = &cp
	}
}

func (m *failoverStateMachine) TriggerFailoverAttempt(t *rapid.T) {
	m.now = m.now.Add(time.Second)
	if m.alreadyDone() {
		return
	}
	racePoint := rapid.SampledFrom([]string{"none", "transcript", "backup", "commit"}).Draw(t, "racePoint")
	raceKind := rapid.IntRange(0, 6).Draw(t, "raceKind")
	transcriptOK := rapid.Bool().Draw(t, "transcriptOK")
	backupFound := rapid.Bool().Draw(t, "backupFound")
	planPersistErr := rapid.Bool().Draw(t, "planPersistErr")
	workPersistErr := rapid.Bool().Draw(t, "workPersistErr")
	rollbackErr := rapid.IntRange(0, 4).Draw(t, "rollbackErr") == 0 // 20% simulated DB outage on rollback
	retireErr := rapid.Bool().Draw(t, "retireErr")
	launchErr := rapid.Bool().Draw(t, "launchErr")

	const err503 = "API Error: 503 no eligible upstream account is currently available"
	sess := proto.Session{
		MachineID:           "box",
		SessionID:           "old-1",
		Status:              m.status,
		Queued:              m.queued,
		Undelivered:         m.undelivered,
		PendingInteractions: m.pendingIx,
		TurnError:           err503,
		TurnErrorKind:       proto.TurnErrorTransient,
		TurnErrorCode:       proto.TurnErrorUpstreamUnavailable,
		UpdatedAt:           m.liveTurnAt,
	}

	callItems := func(_ context.Context, _, _ string, _ any, out any) error {
		if racePoint == "transcript" {
			m.injectOwnerActivity(raceKind)
		}
		if !transcriptOK {
			return errors.New("rpc timeout")
		}
		res := out.(*struct {
			Items   []proto.Item `json:"items"`
			HasMore bool         `json:"has_more"`
		})
		res.Items = []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do work"},
		}
		res.HasMore = false
		return nil
	}

	retiredThisRun := false
	k := [2]string{"box", "old-1"}
	readEntry := func() (db.SessionWork, bool) {
		if e := m.memWorks[k]; e != nil {
			return *e, true
		}
		return db.SessionWork{}, false
	}
	noopLock := func(context.Context) (func(), error) { return func() {}, nil }

	revertPlan := func() {
		if rollbackErr {
			m.rollbackFailed = true
			return
		}
		if m.planRecord != nil && m.planRecord.FromSession == "old-1" && m.planRecord.ToSession == "" {
			m.planRecord = nil
		}
	}

	RunWorkTurn1Failover(
		context.Background(), nil, i18n.En, "box", sess, "no_account", err503, callItems,
		m.ownerGuardAllow,
		func(_ string, _ bool) (string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool, bool) {
			if racePoint == "backup" {
				m.injectOwnerActivity(raceKind)
			}
			if !backupFound {
				return "", assistantwire.ResolvedLaunchWire{}, "", "", "", "", "", "", "", false, false
			}
			return "box", assistantwire.ResolvedLaunchWire{}, "gateway-a", "opus", "gateway-a", "sonnet", "", "Do work", "/repo", false, true
		},
		func(rec assistantwire.PlanTurn1Failover) bool {
			// Exact production commit order: PlanTask patch first, then SessionWork persist;
			// revert PlanTask record if SessionWork persist fails.
			if m.planRecord != nil || planPersistErr {
				return false
			}
			cp := rec
			m.planRecord = &cp
			putDB := func(_ context.Context, w db.SessionWork) error {
				if workPersistErr {
					return errors.New("db write error")
				}
				m.dbWorks[k] = w
				return nil
			}
			if err := PersistWorkTurn1Failover(context.Background(), "box", "old-1", m.turnAt, m.now, true,
				noopLock, readEntry, putDB,
				func(saved db.SessionWork) {
					cp := saved
					m.memWorks[k] = &cp
				},
				func(string, ...any) {}); err != nil {
				revertPlan()
				return false
			}
			if racePoint == "commit" {
				m.injectOwnerActivity(raceKind)
			}
			return true
		},
		func() {
			revertPlan()
			if err := RevertWorkTurn1Failover(context.Background(), "box", "old-1", m.turnAt, m.now,
				noopLock, readEntry,
				func(_ context.Context, w db.SessionWork) error {
					if rollbackErr {
						return errors.New("db rollback error")
					}
					m.dbWorks[k] = w
					return nil
				},
				func(saved db.SessionWork) {
					cp := saved
					m.memWorks[k] = &cp
				},
				func(string, ...any) {}); err != nil {
				m.rollbackFailed = true
			}
		},
		func() error {
			if !m.ownerGuardAllow() {
				m.ownerInterrupted++
			}
			m.totalRetires++
			if retireErr {
				return errors.New("stop refused")
			}
			retiredThisRun = true
			return nil
		},
		func(error) {},
		func(targetMachine string, _ assistantwire.ResolvedLaunchWire, _, _, toL, toM, _, _, _ string, _ bool) (string, string, string, string, error) {
			if !retiredThisRun {
				m.launchWithoutRetire++
			}
			m.totalLaunches++
			if launchErr {
				return "", "", "", "", errors.New("launch failed")
			}
			newKey := [2]string{targetMachine, "repl-1"}
			m.agents = append(m.agents, newKey)
			newWork := db.SessionWork{MachineID: targetMachine, SessionID: "repl-1", Turn1FailoverDone: true}
			m.dbWorks[newKey] = newWork
			cp := newWork
			m.memWorks[newKey] = &cp
			if m.planRecord != nil {
				m.planRecord.ToSession = "repl-1"
			}
			return targetMachine, "repl-1", toL, toM, nil
		},
		func(string, error) {},
		func(string, string, string) {},
	)

	if !m.rollbackFailed && m.totalRetires == 0 && (m.planRecord != nil || HasWorkTurn1FailoverDone(m.memWorks, "box", "old-1", m.agents)) {
		m.burnedWithoutRetire = true
	}
}

func (m *failoverStateMachine) Check(t *rapid.T) {
	if m.totalRetires > 1 {
		t.Fatalf("retireOld ran %d times (> 1 max)", m.totalRetires)
	}
	if m.totalLaunches > 1 {
		t.Fatalf("launch ran %d times (> 1 max)", m.totalLaunches)
	}
	if m.ownerInterrupted > 0 {
		t.Fatalf("retireOld interrupted active owner state %d time(s)", m.ownerInterrupted)
	}
	if m.launchWithoutRetire > 0 {
		t.Fatalf("replacement launched without clean old-session retirement (%d)", m.launchWithoutRetire)
	}
	if m.burnedWithoutRetire {
		t.Fatal("1x failover marker stayed burned even though commit/pre-retire aborted with writable DB")
	}
	// Once 1x marker is persisted on old-1, WorkTurn1PendingEntryState must never hold settlement as pending when not triaging.
	if e := m.memWorks[[2]string{"box", "old-1"}]; e != nil && e.Turn1FailoverDone {
		pending, blocked := WorkTurn1PendingEntryState(proto.Session{UpdatedAt: m.turnAt}, false, e, false, time.Time{}, false)
		if pending || !blocked {
			t.Fatalf("persisted Turn1FailoverDone returned pending=%v blocked=%v, want false/true", pending, blocked)
		}
	}
}

// TestRapidWorkTurn1FailoverStateMachine verifies max-1x durability across restarts, zero dual-live
// zombies, partial-commit rollback, and pre-transcript / pre-retire owner-activity guards.
func TestRapidWorkTurn1FailoverStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sm := newFailoverStateMachine()
		t.Repeat(rapid.StateMachineActions(sm))
	})
}

// TestWorkTurn1FailoverRunnerRegressions records minimized concrete regression cases for
// RunWorkTurn1Failover guard boundaries, rollback, and fail-closed persistence/retirement.
func TestWorkTurn1FailoverRunnerRegressions(t *testing.T) {
	const err503 = "API Error: 503 no eligible upstream account is currently available"
	turnAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	sess := proto.Session{
		MachineID: "box", SessionID: "old-1", Status: proto.StatusDone,
		TurnError: err503, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: turnAt,
	}
	goodItems := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items   []proto.Item `json:"items"`
			HasMore bool         `json:"has_more"`
		})
		res.Items = []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do work"}}
		return nil
	}
	goodSelect := func(string, bool) (string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool, bool) {
		return "box", assistantwire.ResolvedLaunchWire{}, "gateway-a", "opus", "gateway-a", "sonnet", "", "Do work", "/repo", false, true
	}

	t.Run("queued_input_present_before_transcript_never_fetches_items_or_retires", func(t *testing.T) {
		itemsCalled, retired, launched := 0, 0, 0
		ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
			func(context.Context, string, string, any, any) error { itemsCalled++; return nil },
			func() bool { return false },
			goodSelect,
			func(assistantwire.PlanTurn1Failover) bool { t.Fatal("commit must not run"); return true },
			nil,
			func() error { retired++; return nil },
			nil,
			func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
				launched++
				return "box", "r1", "gateway-a", "sonnet", nil
			},
			nil, nil)
		if ok || itemsCalled != 0 || retired != 0 || launched != 0 {
			t.Fatalf("got ok=%v items=%d retired=%d launched=%d, want false/0/0/0", ok, itemsCalled, retired, launched)
		}
	})

	t.Run("owner_activity_during_transcript_rpc_aborts_before_backup_and_commit", func(t *testing.T) {
		guardOK := true
		selectCalled, commitCalled, retired, launched := 0, 0, 0, 0
		ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
			func(ctx context.Context, m, meth string, p, out any) error {
				guardOK = false // owner queued input or started Turn 2 while RPC was in flight
				return goodItems(ctx, m, meth, p, out)
			},
			func() bool { return guardOK },
			func(u string, c bool) (string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool, bool) {
				selectCalled++
				return goodSelect(u, c)
			},
			func(assistantwire.PlanTurn1Failover) bool { commitCalled++; return true },
			nil,
			func() error { retired++; return nil },
			nil,
			func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
				launched++
				return "box", "r1", "gateway-a", "sonnet", nil
			},
			nil, nil)
		if ok || selectCalled != 0 || commitCalled != 0 || retired != 0 || launched != 0 {
			t.Fatalf("got ok=%v select=%d commit=%d retired=%d launched=%d, want all 0/false", ok, selectCalled, commitCalled, retired, launched)
		}
	})

	t.Run("persist_work_failure_reverts_plan_failover_record", func(t *testing.T) {
		var planRec *assistantwire.PlanTurn1Failover
		retired, launched := 0, 0
		ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
			goodItems,
			func() bool { return true },
			goodSelect,
			func(rec assistantwire.PlanTurn1Failover) bool {
				cp := rec
				planRec = &cp
				err := PersistWorkTurn1Failover(context.Background(), "box", "old-1", turnAt, turnAt, true,
					func(context.Context) (func(), error) { return func() {}, nil },
					func() (db.SessionWork, bool) { return db.SessionWork{}, false },
					func(context.Context, db.SessionWork) error { return errors.New("session_work write failed") },
					func(db.SessionWork) { t.Fatal("commitMem must not run on DB failure") },
					func(string, ...any) {})
				if err != nil {
					if planRec != nil && planRec.FromSession == "old-1" && planRec.ToSession == "" {
						planRec = nil
					}
					return false
				}
				return true
			},
			nil,
			func() error { retired++; return nil },
			nil,
			func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
				launched++
				return "box", "r1", "gateway-a", "sonnet", nil
			},
			nil, nil)
		if ok || planRec != nil || retired != 0 || launched != 0 {
			t.Fatalf("partial commit left ghost state: ok=%v planRec=%+v retired=%d launched=%d", ok, planRec, retired, launched)
		}
	})

	t.Run("owner_activity_during_commit_rolls_back_marker_and_skips_retire_and_launch", func(t *testing.T) {
		guardOK := true
		rolledBack, retired, launched := 0, 0, 0
		ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
			goodItems,
			func() bool { return guardOK },
			goodSelect,
			func(assistantwire.PlanTurn1Failover) bool {
				guardOK = false // owner acted while plan/work DB commit ran
				return true
			},
			func() { rolledBack++ },
			func() error { retired++; return nil },
			nil,
			func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
				launched++
				return "box", "r1", "gateway-a", "sonnet", nil
			},
			nil, nil)
		if ok || rolledBack != 1 || retired != 0 || launched != 0 {
			t.Fatalf("got ok=%v rolledBack=%d retired=%d launched=%d, want false/1/0/0", ok, rolledBack, retired, launched)
		}
	})

	t.Run("retire_error_aborts_before_launch_without_rolling_back_1x_marker", func(t *testing.T) {
		rolledBack, retireErrCalled, launched := 0, 0, 0
		ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
			goodItems,
			func() bool { return true },
			goodSelect,
			func(assistantwire.PlanTurn1Failover) bool { return true },
			func() { rolledBack++ },
			func() error { return errors.New("stop refused") },
			func(error) { retireErrCalled++ },
			func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
				launched++
				return "box", "r1", "gateway-a", "sonnet", nil
			},
			nil, nil)
		if !ok || rolledBack != 0 || retireErrCalled != 1 || launched != 0 {
			t.Fatalf("got ok=%v rolledBack=%d retireErr=%d launched=%d, want true/0/1/0", ok, rolledBack, retireErrCalled, launched)
		}
	})
}
