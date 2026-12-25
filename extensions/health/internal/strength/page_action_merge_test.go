package strength

import (
	"context"
	"testing"
	"time"
)

// staleReadStore simulates a tool partial update committing after the page
// action's pre-read but before its patch is applied. The page closure must
// merge onto the row the store hands to it, not replay the stale snapshot.
type staleReadStore struct {
	*MemoryStore
	committed bool
}

func (s *staleReadStore) UpdateExercise(ctx context.Context, id ExerciseID, patch func(Exercise) ExerciseInput, at time.Time) (Exercise, error) {
	if !s.committed {
		s.committed = true
		// A concurrent tool update changes only the equipment field.
		if _, err := s.MemoryStore.UpdateExercise(ctx, id, func(cur Exercise) ExerciseInput {
			return ExerciseInput{
				Name: cur.Name, Aliases: cur.Aliases,
				PrimaryMuscles: cur.PrimaryMuscles, SecondaryMuscles: cur.SecondaryMuscles,
				Equipment: "dumbbell", WeightRule: cur.WeightRule, Setting: cur.Setting,
			}
		}, at); err != nil {
			return Exercise{}, err
		}
	}
	return s.MemoryStore.UpdateExercise(ctx, id, patch, at)
}

// TestPageExerciseUpdateMergesConcurrentPartialUpdate mirrors the tool-action
// CAS regression for the page editor: renaming on a stale form must preserve a
// concurrently committed equipment/aliases update.
func TestPageExerciseUpdateMergesConcurrentPartialUpdate(t *testing.T) {
	env := newTestEnv(t)
	store := &staleReadStore{MemoryStore: env.store}
	strength, err := New(Options{
		Store: store, Catalog: env.catalog, Clock: env.clock,
		Location: time.UTC, Locale: "en", Cards: env.projector,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	state := stateJSON(t, pageState{Page: "strength.exercise", Exercise: "ex-bench"})
	actionOK(t, ctx, strength, "en", state, "exercise.update",
		map[string]string{"id": "ex-bench", "name": "Bench press renamed"}, writeAccess())

	got, err := store.Exercise(ctx, "ex-bench")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("exercise missing after update")
	}
	if got.Name != "Bench press renamed" {
		t.Fatalf("name = %q, want the page rename", got.Name)
	}
	if got.Equipment != "dumbbell" {
		t.Fatalf("equipment = %q, want the concurrent tool update preserved", got.Equipment)
	}
	if len(got.Aliases) != 1 || got.Aliases[0] != "bench" {
		t.Fatalf("aliases = %v, want the existing aliases preserved", got.Aliases)
	}
}
