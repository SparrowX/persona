package permconfirm_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Shared minimized counterexamples from spec/fixtures/counterexamples (U1 "What you see is what you approve").
// The Go server must refuse every stale or unconfirmable owner confirmation fail-closed.
type counterexampleStep struct {
	Kind         string                                `json:"kind"`
	Index        int                                   `json:"index"`
	Rows         []assistantwire.TaskPermissionPreview `json:"rows"`
	ReadyCount   int                                   `json:"ready_count"`
	BlockedCount int                                   `json:"blocked_count"`
}

type counterexampleExpected struct {
	Outcome   string `json:"outcome"`
	Mutation  string `json:"mutation"`
	Violation string `json:"violation"`
}

type counterexampleFixture struct {
	SchemaVersion  int                    `json:"schema_version"`
	FixtureID      string                 `json:"fixture_id"`
	Domain         string                 `json:"domain"`
	Invariant      string                 `json:"invariant"`
	SourceLayer    string                 `json:"source_layer"`
	Seed           int64                  `json:"seed"`
	OriginalLength int                    `json:"original_length"`
	MinimizedSteps []counterexampleStep   `json:"minimized_steps"`
	Expected       counterexampleExpected `json:"expected"`
}

func counterexampleCounts(rows []assistantwire.TaskPermissionPreview) (ready, blocked int) {
	for _, row := range rows {
		if row.Reason == "" {
			ready++
		} else {
			blocked++
		}
	}
	return ready, blocked
}

func TestCounterexampleReplay(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "..", "spec", "fixtures", "counterexamples")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read counterexample fixtures: %v", err)
	}
	replayed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("%s: read: %v", entry.Name(), err)
		}
		var fixture counterexampleFixture
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatalf("%s: decode: %v", entry.Name(), err)
		}
		if fixture.Domain != "plan-permissions" {
			continue
		}
		replayed++
		if fixture.SchemaVersion != 1 || fixture.Invariant != "U1" || fixture.FixtureID == "" {
			t.Fatalf("%s: unexpected header %+v", entry.Name(), fixture)
		}
		if len(fixture.MinimizedSteps) == 0 || fixture.OriginalLength <= len(fixture.MinimizedSteps) {
			t.Fatalf("%s: expected a shrunk minimized trace (original %d, minimized %d)", entry.Name(), fixture.OriginalLength, len(fixture.MinimizedSteps))
		}
		if fixture.Expected.Outcome != "refused" && fixture.Expected.Outcome != "accepted" {
			t.Fatalf("%s: unknown expected outcome %q", entry.Name(), fixture.Expected.Outcome)
		}

		var displayed, fresh []assistantwire.TaskPermissionPreview
		var confirmed []int
		confirmedRows := map[int]assistantwire.TaskPermissionPreview{}
		outcome := ""
		for stepIndex, step := range fixture.MinimizedSteps {
			switch step.Kind {
			case "preview":
				displayed = slices.Clone(step.Rows)
				fresh = slices.Clone(step.Rows)
				confirmed = nil
				confirmedRows = map[int]assistantwire.TaskPermissionPreview{}
			case "confirm":
				if step.Index >= 0 && step.Index < len(displayed) && permconfirm.OwnerConfirmable(displayed[step.Index]) {
					confirmed = append(confirmed, step.Index)
					confirmedRows[step.Index] = displayed[step.Index]
				}
			case "server_refresh":
				fresh = slices.Clone(step.Rows)
			case "start":
				if displayed == nil || fresh == nil {
					t.Fatalf("%s step %d: start before preview", fixture.FixtureID, stepIndex)
				}
				// The client submits the preview it displayed, marking the confirmations it recorded.
				valid := make([]int, 0, len(confirmed))
				for _, index := range confirmed {
					if index >= 0 && index < len(displayed) && permconfirm.OwnerConfirmable(displayed[index]) && displayed[index].Revision != "" {
						valid = append(valid, index)
					}
				}
				submitted := permconfirm.MarkOwnerConfirmed(slices.Clone(displayed), valid)
				ready, blocked := counterexampleCounts(fresh)
				err := permconfirm.CheckConfirmedReview(submitted, fresh, ready, blocked, true)
				if err == nil {
					outcome = "accepted"
				} else {
					outcome = "refused"
					review, ok := permconfirm.ConflictReview(err)
					if !ok {
						t.Fatalf("%s step %d: refusal is not a preview conflict: %v", fixture.FixtureID, stepIndex, err)
					}
					if !reflect.DeepEqual(review.Permissions, fresh) || review.ReadyCount != ready || review.BlockedCount != blocked {
						t.Fatalf("%s step %d: conflict review = %+v, want fresh rows and counts %d/%d", fixture.FixtureID, stepIndex, review, ready, blocked)
					}
				}
				// A buggy client that keeps the earlier confirmation and marks the stale snapshot it saw must also be
				// refused by the server.
				if len(confirmedRows) > 0 {
					staleIndices := make([]int, 0, len(confirmedRows))
					for index := range confirmedRows {
						staleIndices = append(staleIndices, index)
					}
					sort.Ints(staleIndices)
					stale := permconfirm.MarkOwnerConfirmed(slices.Clone(displayed), staleIndices)
					if staleErr := permconfirm.CheckConfirmedReview(stale, fresh, ready, blocked, true); staleErr == nil {
						t.Fatalf("%s step %d: server accepted an explicitly marked stale confirmation", fixture.FixtureID, stepIndex)
					}
				}
			default:
				t.Fatalf("%s step %d: unknown action kind %q", fixture.FixtureID, stepIndex, step.Kind)
			}
		}
		if outcome != fixture.Expected.Outcome {
			t.Fatalf("%s: outcome = %q, want %q", fixture.FixtureID, outcome, fixture.Expected.Outcome)
		}
	}
	if replayed < 2 {
		t.Fatalf("replayed %d plan-permissions counterexamples, want at least 2", replayed)
	}
}
