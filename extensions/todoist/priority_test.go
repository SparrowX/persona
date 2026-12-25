package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The Todoist apps show P1 (highest) to P4 (default); the API stores 4 (urgent) to 1 (normal).
func TestFlipPriority(t *testing.T) {
	for shown, api := range map[int]int{1: 4, 2: 3, 3: 2, 4: 1} {
		if got := flipPriority(shown); got != api {
			t.Errorf("flipPriority(P%d) = %d, want API %d", shown, got, api)
		}
		if got := flipPriority(api); got != shown {
			t.Errorf("flipPriority(API %d) = %d, want P%d", api, got, shown)
		}
	}
	for _, p := range []int{0, -1, 5} {
		if got := flipPriority(p); got != p {
			t.Errorf("flipPriority(%d) = %d, want it unchanged", p, got)
		}
	}
}

// A task created with the form's priority left alone is an ordinary task in Todoist, not an urgent one.
func TestCreateFormDefaultPriorityIsTodoistDefault(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "create", CreateID: "create-default"})}}
	form, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	var preset string
	for _, item := range form.Sections[0].Items {
		if item.Name == "priority" {
			preset = item.Value
		}
	}
	if preset != "4" {
		t.Fatalf("the form presets priority %q, want 4 (P4, the default)", preset)
	}
	r.Values = map[string]string{"content": "Buy milk", "priority": preset}
	r.Action = "submit-create"
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.State, r.Action = res.View.State, "confirm-create"
	if _, err := a.action(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) != 1 || f.bodies[0]["priority"] != float64(1) {
		t.Fatalf("the form default was sent as %v, want one create with API priority 1 (normal)", f.bodies)
	}
}

func TestCreateAndUpdateSendPriorityOnTheAPIScale(t *testing.T) {
	for shown, api := range map[int]float64{1: 4, 2: 3, 3: 2, 4: 1} {
		f := newFakeTodoist(t)
		a := f.app()
		args, _ := json.Marshal(map[string]any{"content": "Task", "priority": shown})
		if _, err := a.doAction(t.Context(), "create-p", "todoist_create", args); err != nil {
			t.Fatal(err)
		}
		args, _ = json.Marshal(map[string]any{"id": "opaque-long-task-1", "priority": shown})
		if _, err := a.doAction(t.Context(), "update-p", "todoist_update", args); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		if len(f.bodies) != 2 || f.bodies[0]["priority"] != api || f.bodies[1]["priority"] != api {
			t.Errorf("P%d was sent as %v; want a create and an update with API priority %v", shown, f.bodies, api)
		}
		f.mu.Unlock()
	}
}

// The confirmation and the write receipt keep the scale the user and the model used.
func TestPriorityConfirmationAndReceiptKeepTheShownScale(t *testing.T) {
	two := 2
	patch, err := (updateArgs{ID: "opaque-long-task-1", Priority: &two}).patch()
	if err != nil {
		t.Fatal(err)
	}
	if *patch.Priority != 2 || *patch.request().Priority != 3 || *patch.Priority != 2 {
		t.Fatalf("patch %d, request %d: want the patch on the shown scale and only the request converted", *patch.Priority, *patch.request().Priority)
	}
	in := createArgs{Content: "Task", Priority: 1}
	if in.body()["priority"] != 1 || in.request()["priority"] != 4 {
		t.Fatalf("body %v, request %v", in.body()["priority"], in.request()["priority"])
	}
	if _, ok := (createArgs{Content: "Task"}).request()["priority"]; ok {
		t.Fatal("an omitted priority was sent")
	}
}

func TestReadShowsPriorityAsTheAppsDo(t *testing.T) {
	for api, want := range map[int]string{4: "priority: P1", 3: "priority: P2", 2: "priority: P3", 1: "priority: P4"} {
		if got := formatTask(task{ID: "t", Content: "Task", Priority: api}, contextData{}, time.UTC, false); !strings.Contains(got, want) {
			t.Errorf("API priority %d reads %q, want %q", api, got, want)
		}
	}
	if got := formatTask(task{ID: "t", Content: "Task"}, contextData{}, time.UTC, false); strings.Contains(got, "priority") {
		t.Errorf("a task without a priority reads %q", got)
	}
}
