package schedule

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestManualCalendarStartKeepsOutstandingOccurrence(t *testing.T) {
	due := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	for _, repeat := range []string{RepeatDaily, RepeatCron} {
		for _, first := range []bool{false, true} {
			name := repeat
			if first {
				name += "/new"
			} else {
				name += "/legacy"
			}
			t.Run(name, func(t *testing.T) {
				task := dailyCatchUpTask(0)
				if repeat == RepeatCron {
					task.Repeat = repeat
					task.Time = ""
					task.Cron = "0 9 * * *"
				}
				if first {
					task.LastRun = time.Time{}
					task.ArmedAt = due.Add(-time.Hour)
				}
				original := task
				for _, offset := range []time.Duration{time.Minute, 2 * time.Minute} {
					task.startManual(due.Add(offset))
					if !task.LastRun.Equal(due.Add(offset)) {
						t.Fatal("lost the manual start")
					}
					raw, err := json.Marshal(task)
					if err != nil {
						t.Fatal(err)
					}
					var restored Task
					if err := json.Unmarshal(raw, &restored); err != nil {
						t.Fatal(err)
					}
					task = restored
					if !task.calendarThrough().Equal(original.LastRun) {
						t.Fatal("manual launch consumed a calendar occurrence")
					}
				}
				now := due.Add(3 * time.Minute)
				held := planCatchUpTask(t, task, now, true)
				if len(held.due) != 0 || len(held.skipped) != 0 {
					t.Fatal("busy calendar advanced")
				}
				batch := planCatchUpTask(t, held.tasks[0], now, false)
				if len(batch.due) != 1 || !batch.due[0].due.Equal(due) {
					t.Fatalf("outstanding slot lost: %+v", batch.due)
				}
				next := planCatchUpTask(t, batch.tasks[0], now.Add(time.Minute), false)
				if len(next.due)+len(next.skipped) != 0 {
					t.Fatal("calendar slot dispatched twice")
				}
			})
		}
	}
}

func TestManualCalendarCursorSurvivesEditsAndConcurrentStarts(t *testing.T) {
	old := dailyCatchUpTask(0)
	due := old.LastRun.Add(24 * time.Hour)
	manual, automatic := old, old
	manual.startManual(due.Add(time.Minute))
	automatic.Started(due)
	edit := old
	edit.Title = "Changed title"
	if err := MergeTaskEditRuntime(&edit, old, manual); err != nil {
		t.Fatal(err)
	}
	if !edit.calendarThrough().Equal(old.LastRun) || !edit.LastRun.Equal(manual.LastRun) {
		t.Fatal("edit replaced a runtime clock")
	}
	for _, pair := range [][2]Task{{manual, automatic}, {automatic, manual}} {
		got := mergeTasksDelta([]Task{old}, []Task{pair[0]}, []Task{pair[1]})[0]
		if !got.LastRun.Equal(manual.LastRun) || !got.calendarThrough().Equal(due) {
			t.Fatalf("merged start %v, calendar %v", got.LastRun, got.calendarThrough())
		}
	}
}

func TestOwnerSkipAfterManualStartConsumesOnlyItsSlot(t *testing.T) {
	task := dailyCatchUpTask(0)
	due := task.LastRun.Add(24 * time.Hour)
	task.SkipNextAt = due
	task.startManual(due.Add(time.Minute))
	task.ConsumeOwnerSkip(i18n.En)
	if !task.calendarThrough().Equal(due) || !task.LastRun.Equal(due.Add(time.Minute)) {
		t.Fatal("owner skip moved the wrong clock")
	}
	if _, next := task.CalendarDue(due.Add(2*time.Minute), time.UTC); !next.IsZero() {
		t.Fatal("owner skip was replayed")
	}
}

func TestManualStartKeepsBriefingAndIntervalSemantics(t *testing.T) {
	task := dailyCatchUpTask(0)
	now := task.LastRun.Add(24*time.Hour + time.Minute)
	task.Facts = true
	task.startManual(now)
	if _, next := task.CalendarDue(now, time.UTC); !next.IsZero() {
		t.Fatal("briefing must share the slot")
	}
	interval := Task{Repeat: RepeatInterval, At: now}
	interval.startManual(now.Add(time.Minute))
	if !interval.At.Equal(now) || interval.CalendarCursor != nil {
		t.Fatal("interval cadence changed")
	}
}

func TestAgentExecutionBoundary(t *testing.T) {
	for _, mode := range []string{"", "agent", "script", "unknown"} {
		task := dailyCatchUpTask(0)
		task.Mode = mode
		valid := mode == "" || mode == "agent"
		if (CheckTask(&task, task.LastRun) == nil) != valid {
			t.Fatalf("unexpected mode admission for %q", mode)
		}
		if !valid {
			// A missing host would panic if any Agent preparation ran.
			got := new(Component).runTaskOnce(task, time.Time{}, time.Time{}, false, false, 0, nil)
			if !got.handled || got.err == nil {
				t.Fatal("unsupported mode reached the executor")
			}
		}
	}
	for _, input := range []string{`{"mode":"script","prompt":"check"}`, `{"script":{},"mode":"agent"}`, `{"mode":null}`, `{"Mode":"agent","mode":"agent"}`} {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(input), &raw); err != nil {
			t.Fatal(err)
		}
		if checkAgentInput(raw) == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestPendingOccurrenceChecksItsOwnClockAndDefinition(t *testing.T) {
	task := dailyCatchUpTask(0)
	start := task.LastRun.Add(24 * time.Hour)
	task.Started(start)
	wait := NewScheduledDispatchWait(task, start, start, start)
	manual := start.Add(time.Minute)
	task.startManual(manual)
	if !wait.Dispatch.matchesDefinition(task) || !task.occurrenceStart(true).Equal(start) || !task.occurrenceStart(false).Equal(manual) {
		t.Fatal("a manual start invalidated the pending calendar run")
	}
	task.Prompt = "Revised instruction"
	if wait.Dispatch.matchesDefinition(task) {
		t.Fatal("old dispatch accepted a changed prompt")
	}
	wait.Dispatch.Definition = ""
	if !wait.Dispatch.matchesDefinition(task) {
		t.Fatal("legacy wait was rejected")
	}
	once := Task{ID: "once", Repeat: RepeatOnce, Enabled: true, At: start, Prompt: "Check"}
	one := NewScheduledDispatchWait(once, start, start, start)
	once.Enabled = false
	if !one.Dispatch.matchesDefinition(once) {
		t.Fatal("one-off admission invalidated itself")
	}
}

func TestPendingManualRunDoesNotMatchCoincidentScheduledResult(t *testing.T) {
	task := dailyCatchUpTask(0)
	at := task.LastRun.Add(24 * time.Hour)
	d := NewScheduledDispatchWait(task, at, at, at).Dispatch
	d.RunManual = true
	runs := []ScheduleRun{{RefID: task.ID, Due: at, At: at}}
	if _, ok := findScheduledOccurrenceRun(runs, d); ok {
		t.Fatal("automatic result consumed the manual wait")
	}
	runs[0].Manual = true
	if _, ok := findScheduledOccurrenceRun(runs, d); !ok {
		t.Fatal("manual result was not recognized after restart")
	}
}

func TestManualWaitIdentityIsIndependentExceptForBriefings(t *testing.T) {
	task := dailyCatchUpTask(0)
	at := task.LastRun.Add(24 * time.Hour)
	for _, briefing := range []bool{true, false} {
		task.Facts = briefing
		auto := NewScheduledDispatchWait(task, at, at, at)
		first := newOccurrenceWait(task, at, at, at, true)
		again := newOccurrenceWait(task, at, at, at.Add(time.Minute), true)
		if first.ID != again.ID || !first.Dispatch.RunManual || (first.ID == auto.ID) != briefing {
			t.Fatalf("bad delivery identity for briefing=%v", briefing)
		}
	}
}

// A manual launch is a separate attempt: it must not clear the automatic
// schedule's deterministic failure backoff before the run settles (#40514).
func TestManualRunPreservesScheduledFailureBackoff(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	until := now.Add(time.Hour)
	task := Task{
		ID: "manual-backoff", Title: "Manual retry", Prompt: "ping", Repeat: RepeatInterval, EveryMinutes: 10,
		Enabled: true, At: now.Add(-time.Minute), MachineID: "mac", SessionID: "chat-1",
		DeterministicFails: 3, FailureBackoffUntil: until,
	}
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}
	c, h, _ := newBusyScheduleHarness(t, task.ID, idle)
	c.sched.Tasks = []Task{task}

	entered := make(chan struct{})
	release := make(chan struct{})
	h.sendFn = func(busyCallRecord) error {
		close(entered)
		<-release
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.RunTaskNow(t.Context(), task.ID, now)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("manual run did not reach the send")
	}
	c.sched.Mu.Lock()
	got := c.sched.Tasks[0]
	c.sched.Mu.Unlock()
	if got.DeterministicFails != 3 || !got.FailureBackoffUntil.Equal(until) {
		t.Fatalf("manual launch cleared the scheduled backoff: fails=%d until=%v",
			got.DeterministicFails, got.FailureBackoffUntil)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTaskNow: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("manual run did not return after release")
	}
}
