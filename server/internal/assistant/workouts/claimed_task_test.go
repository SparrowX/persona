package workouts

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

// TestEnsureClaimedTaskPreservesMeasurements pins the claimed plugin path: the
// validated report document is embedded in the task prompt instead of an empty
// Data block, so cardio measurements survive until the task runs.
func TestEnsureClaimedTaskPreservesMeasurements(t *testing.T) {
	c, h := newFake(t)
	ctx := context.Background()

	report := `{"id":"w-run-1","activity":"Running","duration":1820.5,"distance":5230.4,` +
		`"energy":410.2,"elevation_gain":42,"heart_rate_avg":148,"heart_rate_max":171,` +
		`"heart_rate":[{"minute":1,"bpm":142},{"minute":2,"bpm":150}],` +
		`"splits":[{"km":1,"seconds":355.1},{"km":2,"seconds":352.4}]}`

	taskID, created, err := c.EnsureClaimedTask(ctx, "workout-w-run-1", "w-run-1", "Morning run", "Running", report)
	if err != nil || !created || taskID != "workout-w-run-1" {
		t.Fatalf("ensure = %q created=%v err=%v", taskID, created, err)
	}
	if len(h.sc.Tasks) != 1 {
		t.Fatalf("tasks = %+v", h.sc.Tasks)
	}
	task := h.sc.Tasks[0]
	if task.WorkoutID != "w-run-1" || task.Title != "Morning run" || task.Space != identity.SpaceHealth {
		t.Fatalf("task header = %+v", task)
	}
	for _, want := range []string{
		`"duration":1820.5`, `"distance":5230.4`, `"energy":410.2`, `"elevation_gain":42`,
		`"heart_rate_avg":148`, `"heart_rate_max":171`,
		`"heart_rate":[{"minute":1,"bpm":142}`, `"splits":[{"km":1,"seconds":355.1}`,
	} {
		if !strings.Contains(task.Prompt, want) {
			t.Fatalf("prompt missing measurement %q\nprompt:\n%s", want, task.Prompt)
		}
	}

	// A retried commit is idempotent: the existing task is returned untouched
	// even when the retry carries a different document.
	retryID, created, err := c.EnsureClaimedTask(ctx, "workout-w-run-1", "w-run-1", "Morning run", "Running", `{"id":"w-run-1"}`)
	if err != nil || created || retryID != "workout-w-run-1" {
		t.Fatalf("retry = %q created=%v err=%v", retryID, created, err)
	}
	if len(h.sc.Tasks) != 1 || h.sc.Tasks[0].Prompt != task.Prompt {
		t.Fatalf("retry overwrote task: %+v", h.sc.Tasks)
	}

	// The same deterministic task id must never be rebound to another workout.
	if _, _, err := c.EnsureClaimedTask(ctx, "workout-w-run-1", "w-other", "Other", "Running", report); err == nil {
		t.Fatal("workout identity mismatch accepted")
	}
}

// TestEnsureClaimedTaskRejectsEmptyIdentity keeps the fail-closed validation.
func TestEnsureClaimedTaskRejectsEmptyIdentity(t *testing.T) {
	c, _ := newFake(t)
	if _, _, err := c.EnsureClaimedTask(context.Background(), "", "w1", "t", "Running", "{}"); err == nil {
		t.Fatal("empty task id accepted")
	}
	if _, _, err := c.EnsureClaimedTask(context.Background(), "workout-w1", "", "t", "Running", "{}"); err == nil {
		t.Fatal("empty workout id accepted")
	}
}
