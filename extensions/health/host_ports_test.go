package main

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

// fakeTaskHub records host.health.workout.task calls and can emulate an older
// strict-decoding hub or a transient host error.
type fakeTaskHub struct {
	t          *testing.T
	calls      []hostWorkoutTaskParams
	rejectWith *ext.Error
	// rejectEvenWithoutReport models invalid_params unrelated to the report field.
	rejectEvenWithoutReport bool
}

func (f *fakeTaskHub) Call(_ context.Context, method string, params, out any) error {
	if method != hostWorkoutTaskMethod {
		f.t.Fatalf("method = %q, want %q", method, hostWorkoutTaskMethod)
	}
	in, ok := params.(hostWorkoutTaskParams)
	if !ok {
		f.t.Fatalf("params type %T", params)
	}
	f.calls = append(f.calls, in)
	if f.rejectWith != nil && (in.Report != "" || f.rejectEvenWithoutReport) {
		return f.rejectWith
	}
	res, ok := out.(*hostWorkoutTaskResult)
	if !ok {
		f.t.Fatalf("out type %T", out)
	}
	res.TaskID = "task-1"
	res.Created = true
	return nil
}

func workoutTaskWithReport() devices.WorkoutTask {
	return devices.WorkoutTask{
		ID:             "task-1",
		WorkoutID:      "workout-1",
		IdempotencyKey: "key-1",
		Title:          "Bench press",
		Activity:       "strength",
		TrainingDay:    devices.TrainingDay{Date: "2026-12-25"},
		ReportDocument: `{"start":"2026-12-25T09:00:00Z"}`,
	}
}

func TestEnsureWorkoutTaskRetriesWithoutReportOnOldHub(t *testing.T) {
	hub := &fakeTaskHub{t: t, rejectWith: &ext.Error{
		Code:    "invalid_params",
		Message: `json: unknown field "report"`,
	}}
	port := &hostWorkoutTasks{hub: hub}

	confirmation, err := port.EnsureWorkoutTask(context.Background(), workoutTaskWithReport())
	if err != nil {
		t.Fatalf("old hub fallback must succeed, got %v", err)
	}
	if confirmation.TaskID != "task-1" || !confirmation.Created {
		t.Fatalf("confirmation = %+v", confirmation)
	}
	if len(hub.calls) != 2 {
		t.Fatalf("calls = %d, want exactly one retry", len(hub.calls))
	}
	if hub.calls[0].Report == "" {
		t.Fatal("first call must carry the report payload")
	}
	if hub.calls[1].Report != "" {
		t.Fatalf("retry must omit report, got %q", hub.calls[1].Report)
	}
	if hub.calls[1].TaskID != "task-1" || hub.calls[1].IdempotencyKey != "key-1" {
		t.Fatalf("retry must keep the same task identity: %+v", hub.calls[1])
	}
}

func TestEnsureWorkoutTaskKeepsReportOnNewHub(t *testing.T) {
	hub := &fakeTaskHub{t: t}
	port := &hostWorkoutTasks{hub: hub}

	confirmation, err := port.EnsureWorkoutTask(context.Background(), workoutTaskWithReport())
	if err != nil {
		t.Fatalf("new hub call failed: %v", err)
	}
	if confirmation.TaskID != "task-1" {
		t.Fatalf("confirmation = %+v", confirmation)
	}
	if len(hub.calls) != 1 {
		t.Fatalf("calls = %d, want one", len(hub.calls))
	}
	if got := hub.calls[0].Report; got != `{"start":"2026-12-25T09:00:00Z"}` {
		t.Fatalf("report not preserved: %q", got)
	}
}

func TestEnsureWorkoutTaskDoesNotDegradeOnOtherErrors(t *testing.T) {
	for _, code := range []string{"unavailable", "permission_denied"} {
		t.Run(code, func(t *testing.T) {
			hub := &fakeTaskHub{t: t, rejectWith: &ext.Error{Code: code, Message: code}}
			port := &hostWorkoutTasks{hub: hub}

			_, err := port.EnsureWorkoutTask(context.Background(), workoutTaskWithReport())
			var wireErr *ext.Error
			if !errors.As(err, &wireErr) || wireErr.Code != code {
				t.Fatalf("err = %v, want %s", err, code)
			}
			if len(hub.calls) != 1 {
				t.Fatalf("calls = %d, want no retry for %s", len(hub.calls), code)
			}
		})
	}
	t.Run("network", func(t *testing.T) {
		port := &hostWorkoutTasks{hub: &plainErrorHub{t: t}}
		_, err := port.EnsureWorkoutTask(context.Background(), workoutTaskWithReport())
		if err == nil || err.Error() != "connection reset by peer" {
			t.Fatalf("err = %v, want the transport error unchanged", err)
		}
		if port.hub.(*plainErrorHub).calls != 1 {
			t.Fatalf("network error must not trigger a retry")
		}
	})
}

type plainErrorHub struct {
	t     *testing.T
	calls int
}

func (h *plainErrorHub) Call(_ context.Context, method string, _, out any) error {
	if method != hostWorkoutTaskMethod {
		h.t.Fatalf("method = %q, want %q", method, hostWorkoutTaskMethod)
	}
	h.calls++
	return errors.New("connection reset by peer")
}

func TestEnsureWorkoutTaskWithoutReportDoesNotRetry(t *testing.T) {
	hub := &fakeTaskHub{
		t:                       t,
		rejectWith:              &ext.Error{Code: "invalid_params", Message: "task id required"},
		rejectEvenWithoutReport: true,
	}
	port := &hostWorkoutTasks{hub: hub}

	task := workoutTaskWithReport()
	task.ReportDocument = ""
	_, err := port.EnsureWorkoutTask(context.Background(), task)
	var wireErr *ext.Error
	if !errors.As(err, &wireErr) || wireErr.Code != "invalid_params" {
		t.Fatalf("err = %v, want invalid_params", err)
	}
	if len(hub.calls) != 1 {
		t.Fatalf("calls = %d, want one", len(hub.calls))
	}
}
