package schedule

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnedEventRequiresItsOwnReviewedScope(t *testing.T) {
	c := &Component{}
	task := sampleScriptTask("/work", proto.ScriptJSON, true, "printf test")
	task.Owner = &taskOwner{Module: "example", Slot: "metrics", Key: "binding", Generation: 3, EventsFrom: time.Unix(41, 0)}
	task.ID = ownedTaskID(task.Owner.Module, task.Owner.Key)
	task.Script.Owner = task.Owner.Key
	task.Script.Consumer = "example/metrics"
	task.Script.Generation = 3
	now := time.Unix(42, 0)
	approve := func() {
		t.Helper()
		scope, ok := c.scriptScopeFor(task)
		if !ok {
			t.Fatal("missing scope")
		}
		review, ok := prepareScriptReview(scope, "card", now.Add(time.Minute))
		if !ok {
			t.Fatal("invalid scope")
		}
		if scope.EventSource == "" && bytes.Contains(review.review, []byte("EventSource")) {
			t.Fatal("legacy approval changed")
		}
		if scope.EventSource != "" && !bytes.Contains(review.review, []byte(scope.EventSource)) {
			t.Fatal("trigger missing from review")
		}
		grant, ok := review.approve("card", proto.Resolution{Allow: new(true)}, now)
		if !ok {
			t.Fatal("owner rejected")
		}
		task.Script.Approval = &proto.ScheduledScriptApproval{Digest: grant.hex(), CardID: "card", ApprovedAt: now}
	}
	approve()
	if got := c.grantedOwnedEvent(task); got != "" {
		t.Fatal("manual grant allowed event", got)
	}
	task.Script.EventSource = "delivery.recorded"
	if got := c.grantedOwnedEvent(task); got != "" {
		t.Fatal("existing approval widened", got)
	}
	approve()
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	var restored Task
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if got := c.grantedOwnedEvent(restored); got != "delivery.recorded" {
		t.Fatalf("restored grant=%q", got)
	}
	for name, mutate := range map[string]func(*Task){
		"missing period": func(t *Task) { t.Owner.EventsFrom = time.Time{} },
		"disabled":       func(t *Task) { t.Enabled = false },
		"trigger":        func(t *Task) { t.Script.EventSource = "other" },
		"owner":          func(t *Task) { t.Owner.Key = "replacement" },
		"module":         func(t *Task) { t.Owner.Module = "other" },
		"slot":           func(t *Task) { t.Owner.Slot = "other" },
		"generation":     func(t *Task) { t.Owner.Generation++ },
		"source":         func(t *Task) { t.Script.Program.Source += " " },
		"approval":       func(t *Task) { t.Script.Approval = nil },
		"target":         func(t *Task) { t.ExecutionMachineID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			var edited Task
			if err := json.Unmarshal(raw, &edited); err != nil {
				t.Fatal(err)
			}
			mutate(&edited)
			if got := c.grantedOwnedEvent(edited); got != "" {
				t.Fatalf("changed task retained grant %q", got)
			}
		})
	}
	for _, invalid := range []string{"*", "a.*", "a,b", " delivery", "x y", "TRANSIENT", "a\nb"} {
		task.Script.EventSource = invalid
		if task.Script.Valid() {
			t.Fatalf("accepted event name %q", invalid)
		}
	}
}

func TestOwnedIntervalReactivationRejectsTheDisabledWindow(t *testing.T) {
	ctx := t.Context()
	c, _, _ := newBusyScheduleHarness(t, "unused")
	now := time.Date(2026, 12, 20, 8, 55, 15, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	const module = "example"
	spec := ownedSpec("term")
	if _, err := c.EnsureOwnedTask(ctx, module, spec); err != nil {
		t.Fatal(err)
	}
	toggle := func(on bool) Task {
		t.Helper()
		task, err := c.SetOwnedTaskEnabled(ctx, module, spec.Key, on)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	first := toggle(true)
	if !first.Owner.EventsFrom.Equal(now) {
		t.Fatal("initial activation missing")
	}
	now = now.Add(2 * time.Minute)
	if again := toggle(true); !again.Owner.EventsFrom.Equal(first.Owner.EventsFrom) {
		t.Fatal("reconciliation moved the event boundary")
	}
	toggle(false)
	now = now.Add(time.Hour)
	resumed := toggle(true)
	if !resumed.Owner.EventsFrom.Equal(now) || !first.Owner.EventsFrom.Before(now) {
		t.Fatal("re-enabling retained a stale event boundary or mutated the old snapshot")
	}
}
