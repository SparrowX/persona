package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

// TestCompatWorkoutReportRestoresStrengthContext covers the legacy report
// contract on the claimed plugin endpoint: every set, the previous session,
// PR flags, best values and the matching day plan all reach the prompt.
func TestCompatWorkoutReportRestoresStrengthContext(t *testing.T) {
	env := newX4Env(t)
	exerciseID := x4CreateExercise(t, env)
	ctx := context.Background()

	exercises, err := env.svc.currentStrength().Exercises(ctx, false)
	if err != nil || len(exercises) != 1 {
		t.Fatalf("exercises = %+v err=%v", exercises, err)
	}
	name := exercises[0].Name

	// Previous day's session with a baseline best.
	priorAt := fixedNow.AddDate(0, 0, -1)
	if _, err := env.mem.AddSets(ctx, []strength.Set{{
		ID: "set-report-prior", ExerciseID: strength.ExerciseID(exerciseID),
		WeightKg: 50, Reps: 8, At: priorAt, WorkoutID: "workout-prior",
	}}); err != nil {
		t.Fatal(err)
	}

	// Matching open plan draft for the workout's local day.
	planDay := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	st := env.svc.currentStrength()
	planDraft, err := st.CreateDraft(ctx, strength.DraftPlan, &planDay)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDraft(ctx, planDraft.ID, planDraft.Revision, strength.DraftBody{
		PlanEntries: []strength.PlanEntry{{ExerciseID: strength.ExerciseID(exerciseID), Sets: 4, Reps: 8}},
	}); err != nil {
		t.Fatal(err)
	}

	// Today's workout with three working sets of differing weights/reps.
	code, body, raw := x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("draft", map[string]any{
		"sets": []map[string]any{
			{"exercise": exerciseID, "weight": 60, "reps": 8},
			{"exercise": exerciseID, "weight": 65, "reps": 5},
			{"exercise": exerciseID, "weight": 40, "reps": 12},
		},
	}, "conv-report-context"))
	if code != 200 || body["ok"] != true {
		t.Fatalf("draft code=%d body=%s", code, raw)
	}
	draftView, _ := body["draft"].(map[string]any)
	draftID, _ := draftView["draft_id"].(string)
	cardID, _ := draftView["card_id"].(string)
	if draftID == "" || cardID == "" {
		t.Fatalf("draft view = %#v", draftView)
	}
	code, settled := x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-report-context",
		"action": "save", "version": 1, "client_msg_id": "cmd-report-context",
		"declared": true, "locale": "en",
	})
	if code != 200 || settled["outcome"] != "done" {
		t.Fatalf("settle code=%d body=%#v", code, settled)
	}
	workoutID, _ := settled["receipt"].(map[string]any)["workout_id"].(string)
	if workoutID == "" {
		t.Fatalf("no workout id: %#v", settled)
	}

	code, reportBody, raw := x4Post(t, env.svc, compatWorkoutReportPath,
		`{"workout_id":"`+workoutID+`","locale":"en"}`)
	if code != 200 || reportBody["found"] != true {
		t.Fatalf("report code=%d body=%s", code, raw)
	}
	prompt, _ := reportBody["prompt"].(string)
	for _, want := range []string{
		workoutID,
		`"day":"2026-12-22"`,
		`"weight":50,"reps":8`,
		`"exercise":"` + name + `"`,
		`"record":true`,
		`"record":false`,
		`"best":{"e1rm":63.33333333333333,"weight":50}`,
		`"exercise":"` + name + `","sets":4,"reps":8`,
		string(planDraft.ID),
		"which prescribed parts were completed",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q\nprompt:\n%s", want, prompt)
		}
	}
	if reportBody["start_day"] != "2026-12-23" {
		t.Fatalf("start_day = %v", reportBody["start_day"])
	}

	// The body locale selects the report language.
	code, jaBody, raw := x4Post(t, env.svc, compatWorkoutReportPath,
		`{"workout_id":"`+workoutID+`","locale":"ja"}`)
	if code != 200 {
		t.Fatalf("ja report code=%d body=%s", code, raw)
	}
	if jaPrompt, _ := jaBody["prompt"].(string); !strings.Contains(jaPrompt, "Japanese") {
		t.Fatalf("ja prompt = %q", jaPrompt)
	}
}

// TestRenderStrengthWorkoutReportPlanOnly covers the no-sets branch: the model
// is directed to show the plan card, and the plan JSON is still included.
func TestRenderStrengthWorkoutReportPlanOnly(t *testing.T) {
	report := &strength.WorkoutReportContext{
		WorkoutID: "workout-plan-only",
		PlanDraft: "draft-plan-only",
		Plan: []strength.StrengthReportPlanSet{{
			Exercise: "Bench press", Sets: 4, Reps: 8,
		}},
	}
	prompt := renderStrengthWorkoutReport(report, "2026-12-23", "en")
	for _, want := range []string{
		`action="show"`, `id="draft-plan-only"`, `"exercise":"Bench press","sets":4,"reps":8`,
		"Do not mark the plan complete yourself",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestRenderStrengthWorkoutReportEmpty(t *testing.T) {
	prompt := renderStrengthWorkoutReport(&strength.WorkoutReportContext{}, "2026-12-23", "zh-Hans")
	if !strings.Contains(prompt, "Simplified Chinese") || !strings.Contains(prompt, "sentence or a photo") {
		t.Fatalf("empty prompt = %q", prompt)
	}
}
