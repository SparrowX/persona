package taskworkspace

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// okrCollectionSlot is the built-in schedules slot declared in module.json.
const okrCollectionSlot = "okr-collection"

// okrCollectionEveryMinutes is the module policy for the dedicated collection
// task. It only controls the scheduler cadence; collection permission and the
// active cycle decide whether the task is armed.
const okrCollectionEveryMinutes = 60

// okrCollectionReconcileInterval is how often the background sweep repairs
// bindings and arming after a missed write or a reload.
const okrCollectionReconcileInterval = time.Minute

// DispatchSchedule is the live slot consumer. The scheduler calls it only for a
// task whose owner marker and registered slot match this module. Admission is
// re-checked at dispatch; a stale tenure, cycle, grant or binding settles as a
// quiet skip with no Agent session and no notification.
func (s *okrStore) DispatchSchedule(ctx context.Context, occurrence modapi.ScheduleOccurrence) error {
	if err := s.ready(); err != nil {
		return err
	}
	if occurrence.OwnerKey == "" || occurrence.TaskID == "" {
		return modapi.ErrScheduleNotEligible
	}
	record, err := s.get(ctx, okrStateCollection, occurrence.OwnerKey)
	if err != nil {
		return err
	}
	if record == nil {
		return modapi.ErrScheduleNotEligible
	}
	b, err := okrDecode[collectionBinding](record)
	if err != nil {
		return err
	}
	if b.Direction == "" || b.Tenure == "" || string(occurrence.TaskID) != b.Task {
		return modapi.ErrScheduleNotEligible
	}
	ticket, cycleView, err := s.admitCollectionWithCycle(ctx, b.Direction, b.Tenure)
	if err != nil {
		if errors.Is(err, errOKRForbidden) {
			return modapi.ErrScheduleNotEligible
		}
		return err
	}
	if err := s.verifyCollectionProof(ticket.binding, cycleView); err != nil {
		if errors.Is(err, errOKRForbidden) {
			return modapi.ErrScheduleNotEligible
		}
		return err
	}
	if occurrence.RequestID != "" {
		if err := s.markManualExecution(ctx, b, occurrence); err != nil {
			if errors.Is(err, errOKRForbidden) {
				return modapi.ErrScheduleNotEligible
			}
			return err
		}
	}
	if occurrence.EventKey != "" {
		if err := s.markEventExecution(ctx, b, occurrence); err != nil {
			if errors.Is(err, errOKRForbidden) {
				return modapi.ErrScheduleNotEligible
			}
			return err
		}
	}
	// Eligible: the scheduler has already recorded the durable occurrence and
	// the ledger is the measurement authority. Reports arrive through the
	// guarded artifact path; this slice starts no model work and sends no
	// notification.
	return nil
}

func okrOwnedTaskSpec(direction, tenure, key string) modapi.OwnedTaskSpec {
	return modapi.OwnedTaskSpec{
		Slot:         okrCollectionSlot,
		Key:          key,
		Direction:    direction,
		Tenure:       tenure,
		Title:        "OKR collection",
		Repeat:       "interval",
		EveryMinutes: okrCollectionEveryMinutes,
	}
}

// reconcileCollections is the idempotent sweep behind binding, arming and
// retirement. Every tenure is reconciled independently: one failure leaves the
// others in place and the next sweep retries without replaying disabled periods.
func (s *okrStore) reconcileCollections(ctx context.Context) error {
	if s.owned == nil {
		return nil
	}
	var errs []error
	seen := make(map[string]bool)

	// Existing bindings cover ended, retired and reloaded tenures even when the
	// direction projection no longer lists the term.
	records, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc,
		[]byte("b/"), okrPrefixEnd([]byte("b/")))
	if err != nil {
		return err
	}
	for i := range records {
		b, decodeErr := okrDecode[collectionBinding](&records[i])
		if decodeErr != nil {
			errs = append(errs, decodeErr)
			continue
		}
		key := collectionKey(b.Direction, b.Tenure)
		seen[key] = true
		if reconcileErr := s.reconcileBoundTenure(ctx, key, b); reconcileErr != nil {
			errs = append(errs, reconcileErr)
		}
	}

	// Active directions without a binding are first-time candidates. Creating
	// the disabled task precedes the reverse-reference write; arming happens
	// only after the reference is saved and eligibility is confirmed.
	if s.directionLister != nil {
		dirs, listErr := s.directionLister.Directions(ctx)
		if listErr != nil {
			return listErr
		}
		for _, dir := range dirs {
			if dir.EndedAt.IsZero() && dir.TenureID != "" {
				key := collectionKey(string(dir.ID), string(dir.TenureID))
				if seen[key] {
					continue
				}
				if reconcileErr := s.reconcileNewTenure(ctx, dir); reconcileErr != nil {
					errs = append(errs, reconcileErr)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// reconcileBoundTenure validates the authoritative seat for an existing
// binding. A ended direction, changed tenure or vanished direction retires the
// exact referenced task; an active tenure is reconciled to the desired arming.
func (s *okrStore) reconcileBoundTenure(ctx context.Context, key string, b collectionBinding) error {
	dir, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(b.Direction))
	if err != nil || !dir.EndedAt.IsZero() || dir.TenureID != modapi.WorkspaceTenureID(b.Tenure) || dir.TenureID == "" {
		return s.retireBoundTask(ctx, key, b.Task)
	}
	return s.reconcileActiveTenure(ctx, string(dir.ID), b.Tenure, key, &b)
}

func (s *okrStore) reconcileNewTenure(ctx context.Context, dir modapi.WorkspaceDirection) error {
	tenure := string(dir.TenureID)
	key := collectionKey(string(dir.ID), tenure)
	return s.reconcileActiveTenure(ctx, string(dir.ID), tenure, key, nil)
}

func (s *okrStore) reconcileActiveTenure(ctx context.Context, direction, tenure, key string, b *collectionBinding) error {
	cur, err := s.owned.EnsureTask(ctx, okrOwnedTaskSpec(direction, tenure, key))
	if err != nil {
		return err
	}
	if b == nil {
		// The reverse reference does not exist yet. Bind only while the task is
		// disabled, which is how EnsureTask creates it; a recovered task that is
		// somehow armed is disarmed first so no period is replayed.
		if cur.Enabled {
			cur, err = s.owned.SetEnabled(ctx, key, false)
			if err != nil {
				return err
			}
		}
		binding := collectionBinding{
			Direction:  direction,
			Tenure:     tenure,
			Task:       string(cur.TaskID),
			Generation: cur.Generation,
		}
		if err := s.bindCollection(ctx, binding); err != nil {
			return err
		}
		b = &binding
	} else if string(cur.TaskID) != b.Task || cur.Generation != b.Generation {
		// The persisted reverse reference disagrees with the live task. Never
		// overwrite it or arm a mismatched definition.
		return errOKRConflict
	}

	_, cycleErr := s.activeCollectionCycle(ctx, direction, tenure)
	eligible := cycleErr == nil
	if cycleErr != nil && !errors.Is(cycleErr, errOKRForbidden) {
		return cycleErr
	}
	if cur.Enabled != eligible {
		if _, err := s.owned.SetEnabled(ctx, key, eligible); err != nil {
			return err
		}
	}
	if eligible {
		if _, err := s.admitCollection(ctx, direction, tenure); err != nil {
			if errors.Is(err, errOKRForbidden) {
				_, _ = s.owned.SetEnabled(ctx, key, false)
				return nil
			}
			return err
		}
	}
	return nil
}

// retireBoundTask disables the task only when key and task id match exactly.
func (s *okrStore) retireBoundTask(ctx context.Context, key, taskID string) error {
	return s.owned.Retire(ctx, key, modapi.OwnedScheduleID(taskID))
}

// runCollectionReconcile is the module background job: one sweep at start,
// then periodically. It exits with the manager context.
func (s *okrStore) runCollectionReconcile(ctx context.Context) error {
	_ = s.reconcileCollections(ctx)
	ticker := time.NewTicker(okrCollectionReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			_ = s.reconcileCollections(ctx)
		}
	}
}
