package taskworkspace

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func mergeCandidateForTest(s *okrStore) mergeCollectionCandidate {
	var p modapi.WorkspaceMergeProof
	p.Repository.Provider = "github"
	p.Repository.InstanceURL = "https://github.com"
	p.Repository.Path = "example/project"
	p.Repository.CanonicalURL = p.Repository.InstanceURL + "/" + p.Repository.Path
	p.PRURL = p.Repository.CanonicalURL + "/pull/42"
	p.HeadOID = "1111111111111111111111111111111111111111"
	p.ResultOID = "2222222222222222222222222222222222222222"
	p.MergedAt = s.now().Add(-time.Minute)
	return mergeCollectionCandidate{direction: "direction", tenure: "term", proof: p}
}

func TestMergeCollectionRejectsAmbiguityBeforeInspection(t *testing.T) {
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	bindForTest(t, s, f, b)
	first := mergeCandidateForTest(s)
	before := f.reads
	for name, alter := range map[string]func(*mergeCollectionCandidate){
		"different direction": func(m *mergeCollectionCandidate) { m.direction = "other" },
		"different tenure":    func(m *mergeCollectionCandidate) { m.tenure = "new" },
		"different result":    func(m *mergeCollectionCandidate) { m.proof.ResultOID = "3333333333333333333333333333333333333333" },
		"different source":    func(m *mergeCollectionCandidate) { m.proof.HeadOID = "4444444444444444444444444444444444444444" },
		"different time":      func(m *mergeCollectionCandidate) { m.proof.MergedAt = s.now() },
	} {
		other := first
		alter(&other)
		if _, err := s.prepareMergeCollection(t.Context(), []mergeCollectionCandidate{first, other}); !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, alter := range map[string]func(*mergeCollectionCandidate){
		"issue link":         func(m *mergeCollectionCandidate) { m.proof.PRURL = m.proof.Repository.CanonicalURL + "/issues/42" },
		"foreign repository": func(m *mergeCollectionCandidate) { m.proof.Repository.Path = "example/other" },
		"short hash":         func(m *mergeCollectionCandidate) { m.proof.ResultOID = "abc" },
		"missing time":       func(m *mergeCollectionCandidate) { m.proof.MergedAt = time.Time{} },
		"future":             func(m *mergeCollectionCandidate) { m.proof.MergedAt = s.now().Add(time.Hour) },
		"no tenure":          func(m *mergeCollectionCandidate) { m.tenure = "" },
	} {
		invalid := first
		alter(&invalid)
		if _, err := s.prepareMergeCollection(t.Context(), []mergeCollectionCandidate{invalid}); !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.reads != before {
		t.Fatalf("inspected schedule %d times", f.reads-before)
	}
}

func TestMergeCollectionUsesDeliveryIdentityAndItsOwnGrant(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	ticket := bindForTest(t, s, f, b)
	m := mergeCandidateForTest(s)
	prepare := func(m mergeCollectionCandidate) (mergeCollectionRequest, error) {
		return s.prepareMergeCollection(ctx, []mergeCollectionCandidate{m})
	}
	if _, err := prepare(m); !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatal("slot approval granted an event", err)
	}
	f.schedule.GrantedEvent = mergeCollectionEvent
	f.schedule.EventSince = s.now()
	if _, err := prepare(m); !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatal("replayed a pre-approval delivery", err)
	}
	f.schedule.EventSince = s.now().Add(-time.Hour)
	first, err := prepare(m)
	if err != nil || first.ticket != ticket || first.key == "" || first.landing != string(m.proof.ResultOID) {
		t.Fatalf("invalid request %+v %v", first, err)
	}
	duplicate, err := s.prepareMergeCollection(ctx, []mergeCollectionCandidate{m, m})
	if err != nil || duplicate != first {
		t.Fatal("duplicate proof changed identity", err)
	}
	m.proof.MergedAt = m.proof.MergedAt.Add(time.Second)
	same, err := prepare(m)
	if err != nil || same.key != first.key {
		t.Fatal("observation time affected identity", err)
	}
	m.proof.PRURL = m.proof.Repository.CanonicalURL + "/pull/43"
	next, err := prepare(m)
	if err != nil || next.key == first.key {
		t.Fatal("distinct deliveries collided", err)
	}
	rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, ticket.cycle)
	if err != nil || len(rows) != 0 {
		t.Fatalf("merge created measurements: %v %v", rows, err)
	}
	if _, err := s.setControls(ctx, okrwire.ControlsPatch{DirectionID: "direction", TenureID: "term", CollectionAuthorized: okrBool(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := prepare(m); !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatal("permission revoked", err)
	}
}

func TestMergeCollectionSkipsUnconfiguredAndInactiveDirections(t *testing.T) {
	for _, status := range []okrwire.CycleStatus{okrwire.CycleStatusDraft, okrwire.CycleStatusPaused, okrwire.CycleStatusActive} {
		s, f, b := collectionStore(t, status)
		if status != okrwire.CycleStatusActive {
			if err := s.bindCollection(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			f.schedule.Enabled = true
		}
		f.schedule.GrantedEvent = mergeCollectionEvent
		f.schedule.EventSince = s.now().Add(-time.Hour)
		before := f.reads
		if _, err := s.prepareMergeCollection(t.Context(), []mergeCollectionCandidate{mergeCandidateForTest(s)}); !errors.Is(err, modapi.ErrScheduleNotEligible) || f.reads != before {
			t.Errorf("status=%v inspections=%d err=%v", status, f.reads-before, err)
		}
	}
}

func TestMergeCollectionRejectsEventsOutsideTheCurrentCycle(t *testing.T) {
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	bindForTest(t, s, f, b)
	f.schedule.GrantedEvent = mergeCollectionEvent
	f.schedule.EventSince = s.now().Add(-30 * 24 * time.Hour)
	event := mergeCandidateForTest(s)
	event.proof.MergedAt = s.now().Add(-7 * 24 * time.Hour)
	if _, err := s.prepareMergeCollection(t.Context(), []mergeCollectionCandidate{event}); !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatal("older cycle admitted", err)
	}
}
