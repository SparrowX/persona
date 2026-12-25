package strength

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func toolStr(s string) *string { return &s }

func toolUpdateExercise(t *testing.T, env *testEnv, req ToolRequest) toolExerciseDTO {
	t.Helper()
	req.Action = "update"
	outcome, err := env.strength.ToolAction(context.Background(), req, "conv-1", "en")
	if err != nil {
		t.Fatalf("ToolAction update: %v", err)
	}
	dto, ok := outcome.Data.(toolExerciseDTO)
	if !ok {
		t.Fatalf("update data type %T", outcome.Data)
	}
	return dto
}

func toolCreateExercise(t *testing.T, env *testEnv, req ToolRequest) toolExerciseDTO {
	t.Helper()
	req.Action = "create"
	outcome, err := env.strength.ToolAction(context.Background(), req, "conv-1", "en")
	if err != nil {
		t.Fatalf("ToolAction create: %v", err)
	}
	dto, ok := outcome.Data.(toolExerciseDTO)
	if !ok {
		t.Fatalf("create data type %T", outcome.Data)
	}
	return dto
}

func TestToolUpdatePreservesOmittedFields(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	const id = ExerciseID("00000000-0000-4000-8000-000000000031")
	env.store.seedExercise(Exercise{
		ID: id, Name: "Bench press",
		Aliases:          []string{"bench", "chest press"},
		PrimaryMuscles:   []string{"chest"},
		SecondaryMuscles: []string{"triceps", "shoulders"},
		Equipment:        "barbell", WeightRule: "with_bar", Setting: "flat bench",
	})

	// A partial update that only renames must not erase the other fields.
	dto := toolUpdateExercise(t, env, ToolRequest{ID: string(id), Name: toolStr("Barbell bench")})
	if dto.Name != "Barbell bench" {
		t.Fatalf("name = %q", dto.Name)
	}
	if got := strings.Join(dto.Aliases, ","); got != "bench,chest press" {
		t.Fatalf("aliases erased: %v", dto.Aliases)
	}
	if got := strings.Join(dto.Primary, ","); got != "chest" {
		t.Fatalf("primary muscles erased: %v", dto.Primary)
	}
	if got := strings.Join(dto.Secondary, ","); got != "triceps,shoulders" {
		t.Fatalf("secondary muscles erased: %v", dto.Secondary)
	}
	if dto.Equipment != "barbell" || dto.WeightRule != "with_bar" || dto.Setting != "flat bench" {
		t.Fatalf("equipment/rule/setting erased: %+v", dto)
	}

	stored, err := env.store.Exercise(ctx, id)
	if err != nil || stored == nil {
		t.Fatalf("reload exercise: %v %v", stored, err)
	}
	if stored.Name != "Barbell bench" || len(stored.Aliases) != 2 ||
		len(stored.PrimaryMuscles) != 1 || len(stored.SecondaryMuscles) != 2 ||
		stored.Equipment != "barbell" || stored.WeightRule != "with_bar" || stored.Setting != "flat bench" {
		t.Fatalf("stored record lost omitted fields: %+v", stored)
	}

	// An explicit empty aliases list clears the field; omission above preserves it.
	dto = toolUpdateExercise(t, env, ToolRequest{
		ID: string(id), Name: toolStr("Barbell bench"), Aliases: []string{},
	})
	if len(dto.Aliases) != 0 {
		t.Fatalf("explicit empty aliases must clear, got %v", dto.Aliases)
	}
	stored, _ = env.store.Exercise(ctx, id)
	if len(stored.Aliases) != 0 || stored.Equipment != "barbell" || stored.Setting != "flat bench" {
		t.Fatalf("explicit clear must keep other omitted fields: %+v", stored)
	}
}

func TestToolConcurrentPartialUpdatesPreserveBothFields(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	// Two concurrent callers patch different fields of the same exercise. Each
	// request is built from the latest row inside the store's CAS/mutex boundary,
	// so neither field may overwrite the other. Run many rounds so the overlap is
	// not scheduler-dependent; this test is meant to run under -race.
	const rounds = 100
	for i := 0; i < rounds; i++ {
		id := ExerciseID(fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1))
		env.store.seedExercise(Exercise{
			ID: id, Name: fmt.Sprintf("Concurrent Base %d", i), Aliases: []string{"bench"},
			PrimaryMuscles: []string{"chest"}, Equipment: "barbell",
		})

		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := env.strength.ToolAction(ctx, ToolRequest{
				Action: "update", ID: string(id), Name: toolStr(fmt.Sprintf("Concurrent %d", i)),
			}, "conv-1", "en")
			errs <- err
		}()
		go func() {
			defer wg.Done()
			<-start
			_, err := env.strength.ToolAction(ctx, ToolRequest{
				Action: "update", ID: string(id),
				Equipment: toolStr("dumbbell"), Aliases: []string{"dup", "bench"},
			}, "conv-1", "en")
			errs <- err
		}()
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d concurrent update: %v", i, err)
			}
		}

		stored, err := env.store.Exercise(ctx, id)
		if err != nil || stored == nil {
			t.Fatalf("round %d reload: %v", i, err)
		}
		if stored.Name != fmt.Sprintf("Concurrent %d", i) {
			t.Fatalf("round %d name lost: %q", i, stored.Name)
		}
		if stored.Equipment != "dumbbell" {
			t.Fatalf("round %d equipment lost: %q", i, stored.Equipment)
		}
		if got := strings.Join(stored.Aliases, ","); got != "dup,bench" {
			t.Fatalf("round %d aliases lost: %v", i, stored.Aliases)
		}
		if len(stored.PrimaryMuscles) != 1 || stored.PrimaryMuscles[0] != "chest" {
			t.Fatalf("round %d unrelated muscles erased: %v", i, stored.PrimaryMuscles)
		}
	}
}

func TestToolUpdateMissingExerciseIsNotFound(t *testing.T) {
	env := newTestEnv(t)
	_, err := env.strength.ToolAction(context.Background(), ToolRequest{
		Action: "update", ID: "00000000-0000-4000-8000-000000000099", Name: toolStr("X"),
	}, "conv-1", "en")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestToolExerciseValidationRejectsInvalidInput(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	const id = ExerciseID("00000000-0000-4000-8000-000000000032")
	env.store.seedExercise(Exercise{
		ID: id, Name: "Bench press", Aliases: []string{"bench"},
		PrimaryMuscles: []string{"chest"}, Equipment: "barbell",
	})

	overlong := strings.Repeat("x", maxExerciseLen+1)
	manyAliases := make([]string, 0, 21)
	for i := 0; i < 21; i++ {
		manyAliases = append(manyAliases, "alias-"+string(rune('a'+i%26))+string(rune('0'+i/26)))
	}
	manyMuscles := make([]string, 0, 13)
	for i := 0; i < 13; i++ {
		manyMuscles = append(manyMuscles, "muscle-"+string(rune('a'+i)))
	}

	invalidCreates := map[string]ToolRequest{
		"missing name":     {Action: "create"},
		"empty alias":      {Action: "create", Name: toolStr("X"), Aliases: []string{" "}},
		"too many aliases": {Action: "create", Name: toolStr("X"), Aliases: manyAliases},
		"overlong name":    {Action: "create", Name: toolStr(overlong)},
		"too many muscles": {Action: "create", Name: toolStr("X"), Primary: manyMuscles},
	}
	for name, req := range invalidCreates {
		t.Run("create/"+name, func(t *testing.T) {
			beforeList, err := env.store.ListExercises(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			before := len(beforeList)
			_, err = env.strength.ToolAction(ctx, req, "conv-1", "en")
			if err == nil || err.Error() != "invalid strength exercise" {
				t.Fatalf("err = %v, want invalid strength exercise", err)
			}
			afterList, err := env.store.ListExercises(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			if after := len(afterList); after != before {
				t.Fatalf("invalid create persisted: %d -> %d", before, after)
			}
		})
	}

	invalidUpdates := map[string]ToolRequest{
		"empty name":       {ID: string(id), Name: toolStr("   ")},
		"empty alias":      {ID: string(id), Aliases: []string{""}},
		"too many aliases": {ID: string(id), Aliases: manyAliases},
		"overlong name":    {ID: string(id), Name: toolStr(overlong)},
		"too many muscles": {ID: string(id), Primary: manyMuscles},
	}
	for name, req := range invalidUpdates {
		t.Run("update/"+name, func(t *testing.T) {
			req.Action = "update"
			_, err := env.strength.ToolAction(ctx, req, "conv-1", "en")
			if err == nil || err.Error() != "invalid strength exercise" {
				t.Fatalf("err = %v, want invalid strength exercise", err)
			}
			stored, getErr := env.store.Exercise(ctx, id)
			if getErr != nil || stored == nil || stored.Name != "Bench press" ||
				len(stored.Aliases) != 1 || len(stored.PrimaryMuscles) != 1 {
				t.Fatalf("invalid update polluted the stored exercise: %+v %v", stored, getErr)
			}
		})
	}
}
