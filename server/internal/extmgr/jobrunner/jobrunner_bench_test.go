package jobrunner_test

import (
	"context"
	"testing"
	"time"

	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/jobrunner"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

// benchJRStore is an O(1) Store double for the runner dispatch benchmark.
type benchJRStore struct {
	due      bool
	claims   int
	settles  int
	acks     int
	leaseEnd int64
}

func (s *benchJRStore) NextPendingDue(context.Context, contract.ModuleExtensionID, string) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (s *benchJRStore) ClaimDue(_ context.Context, ext contract.ModuleExtensionID, key, ownerRun string, _ int, _ time.Time) (jobrunner.ClaimedJob, bool, error) {
	if !s.due {
		return jobrunner.ClaimedJob{}, false, nil
	}
	s.due = false
	s.claims++
	job := storage.JobView{
		ID: "bench-job", Dedup: "bench-dedup", Data: "", State: "leased",
		Attempts: 1, Lease: "bench-lease", LeaseUntil: s.leaseEnd,
	}
	return jobrunner.NewClaimedJob(ext, key, ownerRun, job), true, nil
}

func (s *benchJRStore) Settle(_ context.Context, _ jobrunner.ClaimedJob, outcome jobrunner.Outcome, _ time.Time) error {
	s.settles++
	if outcome.IsAck() {
		s.acks++
	}
	return nil
}

func (s *benchJRStore) ReleaseUnstarted(context.Context, jobrunner.ClaimedJob, time.Time) error {
	return nil
}

func (s *benchJRStore) FenceRun(context.Context, contract.ModuleExtensionID, string) error {
	return nil
}

type benchJRTarget struct{ calls int }

func (p *benchJRTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool { return true }

func (p *benchJRTarget) DispatchJob(context.Context, jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	p.calls++
	return jobrunner.AckOutcome(), nil
}

// BenchmarkRapidJobRunnerRunOnceDispatch measures one full runner dispatch: guard admission,
// invocation context, claim, target call and ack settlement.
func BenchmarkRapidJobRunnerRunOnceDispatch(b *testing.B) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return base }
	ext := contract.ModuleExtensionID("bench-ext")
	key := "queue/bench"
	store := &benchJRStore{leaseEnd: base.Add(30 * time.Second).UnixMilli()}
	target := &benchJRTarget{}
	runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock), jobrunner.WithOwner("bench-owner"))
	runner.SetEnabled(true)
	if _, err := runner.EnableExtension(ext); err != nil {
		b.Fatalf("EnableExtension error = %v", err)
	}
	decl, err := jobrunner.NewQueueDeclaration(ext, key, true, 30, 1, jobrunner.TargetHubOnCall)
	if err != nil {
		b.Fatalf("NewQueueDeclaration error = %v", err)
	}
	if err := runner.DeclareQueue(decl); err != nil {
		b.Fatalf("DeclareQueue error = %v", err)
	}
	ctx := context.Background()
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		store.due = true
		n, err := runner.RunOnce(ctx)
		if err != nil || n != 1 {
			b.Fatalf("RunOnce = (%d, %v), want (1, nil)", n, err)
		}
		sink += n
	}
	if sink == 0 || store.acks == 0 || target.calls == 0 {
		b.Fatalf("no dispatch progress: sink=%d acks=%d calls=%d", sink, store.acks, target.calls)
	}
}

// BenchmarkRapidJobRunnerStateStoreEnqueueClaimAck measures the durable queue path end to end
// for one job: enqueue, atomic claim, ack settlement and inspection.
func BenchmarkRapidJobRunnerStateStoreEnqueueClaimAck(b *testing.B) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ext := contract.ModuleExtensionID("bench-ext")
	const key = "queue/bench-state"
	ctx := context.Background()
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		store := jobrunner.NewStateStore()
		id, err := store.Enqueue(ctx, ext, key, "dedup-bench", []byte("payload"), base.UnixMilli(), base)
		if err != nil {
			b.Fatalf("Enqueue error = %v", err)
		}
		claimed, ok, err := store.ClaimDue(ctx, ext, key, "bench-run", 30, base)
		if err != nil || !ok || claimed.Job().ID != id {
			b.Fatalf("ClaimDue = (%+v, %v, %v), want %q", claimed.Job(), ok, err, id)
		}
		if err := store.Settle(ctx, claimed, jobrunner.AckOutcome(), base); err != nil {
			b.Fatalf("Settle error = %v", err)
		}
		view, ok := store.InspectJob(ext, key, id, base)
		if !ok || view.State != "completed" {
			b.Fatalf("InspectJob = (%+v, %v), want completed", view, ok)
		}
		sink += view.Attempts
	}
	if sink == 0 {
		b.Fatal("no state store progress")
	}
}
