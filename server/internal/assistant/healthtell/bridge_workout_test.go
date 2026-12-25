package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
)

type fakeWorkoutTaskPort struct {
	gotTaskID    string
	gotWorkoutID string
	gotTitle     string
	gotActivity  string
	gotReport    string
	created      bool
	err          error
}

func (p *fakeWorkoutTaskPort) EnsureClaimedTask(_ context.Context, taskID, workoutID, title, activity, report string) (string, bool, error) {
	p.gotTaskID, p.gotWorkoutID, p.gotTitle, p.gotActivity, p.gotReport = taskID, workoutID, title, activity, report
	return taskID, p.created, p.err
}

func TestBridgeWorkoutTaskCarriesReportDocument(t *testing.T) {
	port := &fakeWorkoutTaskPort{created: true}
	b := NewBridge(nil, port, nil)
	ctx := assistantwire.WithExtensionCaller(context.Background(), healthhost.ProviderID)

	report := `{"id":"w1","activity":"Running","duration":1200,"distance":4000,"splits":[{"km":1,"seconds":300}]}`
	params, err := json.Marshal(assistantwire.HealthWorkoutTaskParams{
		TaskID: assistantwire.HealthWorkoutTaskID("workout-w1"), WorkoutID: assistantwire.HealthWorkoutID("w1"),
		IdempotencyKey: "idem-1", Title: "Run", Activity: "Running",
		Report: assistantwire.HealthWorkoutReportDocument(report),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := b.Request(ctx, "host.health.workout.task", params)
	if err != nil || !handled {
		t.Fatalf("request out=%v handled=%v err=%v", out, handled, err)
	}
	result, ok := out.(assistantwire.HealthWorkoutTaskResult)
	if !ok || !result.Created || string(result.TaskID) != "workout-w1" {
		t.Fatalf("result = %#v", out)
	}
	if port.gotReport != report {
		t.Fatalf("report = %q, want %q", port.gotReport, report)
	}
	if port.gotWorkoutID != "w1" || port.gotActivity != "Running" || port.gotTitle != "Run" {
		t.Fatalf("port args = %#v", port)
	}
}

func TestBridgeWorkoutTaskRejectsWrongCaller(t *testing.T) {
	port := &fakeWorkoutTaskPort{}
	b := NewBridge(nil, port, nil)
	ctx := assistantwire.WithExtensionCaller(context.Background(), "other-extension")
	params := json.RawMessage(`{"task_id":"t","workout_id":"w","idempotency_key":"k"}`)
	if _, _, err := b.Request(ctx, "host.health.workout.task", params); err == nil {
		t.Fatal("non-health caller accepted")
	}
	if port.gotTaskID != "" {
		t.Fatal("port invoked for wrong caller")
	}
}

func TestBridgeWorkoutTaskRequiresIdentity(t *testing.T) {
	port := &fakeWorkoutTaskPort{}
	b := NewBridge(nil, port, nil)
	ctx := assistantwire.WithExtensionCaller(context.Background(), healthhost.ProviderID)
	if _, _, err := b.Request(ctx, "host.health.workout.task", json.RawMessage(`{"task_id":"t"}`)); err == nil {
		t.Fatal("missing identity accepted")
	}
	if port.gotTaskID != "" {
		t.Fatal("port invoked for invalid params")
	}

	port.err = errors.New("boom")
	params := json.RawMessage(`{"task_id":"t","workout_id":"w","idempotency_key":"k"}`)
	if _, _, err := b.Request(ctx, "host.health.workout.task", params); !errors.Is(err, port.err) {
		t.Fatalf("err = %v, want boom", err)
	}
}
