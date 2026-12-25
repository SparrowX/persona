package taskworkspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type countingRecords struct {
	modapi.RecordsPort
	commits int
}

func (r *countingRecords) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	r.commits++
	return r.RecordsPort.Commit(ctx, req)
}

// TestDispatchScheduleNeverWritesOrOpensWork covers the slot consumer: an
// eligible occurrence only re-validates and returns (the scheduler records the
// run; artifacts arrive through the guarded ledger path), while every stale
// authority settles as ErrScheduleNotEligible with no record write. There is no
// Agent session and no notification on this path.
func TestDispatchScheduleNeverWritesOrOpensWork(t *testing.T) {
	ctx := t.Context()

	newBound := func(t *testing.T) (*okrStore, *collectionFixture, collectionBinding, *countingRecords) {
		t.Helper()
		s, f, b := collectionStore(t, okrwire.CycleStatusActive)
		records := &countingRecords{RecordsPort: s.records}
		s.records = records
		bindForTest(t, s, f, b)
		records.commits = 0
		return s, f, b, records
	}

	occurrence := func(b collectionBinding) modapi.ScheduleOccurrence {
		return modapi.ScheduleOccurrence{
			OwnerKey: collectionKey(b.Direction, b.Tenure),
			TaskID:   modapi.OwnedScheduleID(b.Task),
			RunID:    "run-1",
		}
	}

	t.Run("eligible dispatch writes nothing", func(t *testing.T) {
		s, _, b, records := newBound(t)
		if err := s.DispatchSchedule(ctx, occurrence(b)); err != nil {
			t.Fatalf("eligible dispatch: %v", err)
		}
		if records.commits != 0 {
			t.Fatalf("dispatch committed %d batches", records.commits)
		}
		rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
		if err != nil || len(rows) != 0 {
			t.Fatalf("dispatch wrote observations: %d err=%v", len(rows), err)
		}
	})

	ineligible := []struct {
		name   string
		change func(*okrStore, *collectionFixture, collectionBinding)
	}{
		{"grant revoked", func(s *okrStore, f *collectionFixture, b collectionBinding) {
			_, err := s.setControls(ctx, okrwire.ControlsPatch{
				DirectionID:          okrwire.DirectionID(b.Direction),
				TenureID:             okrwire.TenureID(b.Tenure),
				CollectionAuthorized: okrBool(false),
			})
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"direction ended", func(s *okrStore, f *collectionFixture, b collectionBinding) {
			f.seat.EndedAt = time.Unix(10, 0)
		}},
		{"tenure changed", func(s *okrStore, f *collectionFixture, b collectionBinding) {
			f.seat.TenureID = modapi.WorkspaceTenureID("next-term")
		}},
		{"task identity changed", func(s *okrStore, f *collectionFixture, b collectionBinding) {
			f.schedule.TaskID = modapi.OwnedScheduleID("replacement")
		}},
		{"task disabled", func(s *okrStore, f *collectionFixture, b collectionBinding) {
			f.schedule.Enabled = false
		}},
		{"generation changed", func(s *okrStore, f *collectionFixture, b collectionBinding) {
			f.schedule.Generation++
		}},
	}
	for _, tc := range ineligible {
		t.Run(tc.name, func(t *testing.T) {
			s, f, b, records := newBound(t)
			tc.change(s, f, b)
			records.commits = 0
			err := s.DispatchSchedule(ctx, occurrence(b))
			if !errors.Is(err, modapi.ErrScheduleNotEligible) {
				t.Fatalf("err = %v, want ErrScheduleNotEligible", err)
			}
			if records.commits != 0 {
				t.Fatalf("ineligible dispatch committed %d batches", records.commits)
			}
		})
	}

	t.Run("missing binding", func(t *testing.T) {
		s, _, b := collectionStore(t, okrwire.CycleStatusActive)
		records := &countingRecords{RecordsPort: s.records}
		s.records = records
		if err := s.DispatchSchedule(ctx, occurrence(b)); !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("err = %v, want ErrScheduleNotEligible", err)
		}
		if records.commits != 0 {
			t.Fatalf("unbound dispatch committed %d batches", records.commits)
		}
	})
}
