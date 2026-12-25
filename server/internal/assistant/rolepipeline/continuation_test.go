package rolepipeline

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type changingNudgeSession struct {
	*selfHealHost
	second []proto.Session
	known  bool
}

func (h *changingNudgeSession) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	h.stageSessions++
	if h.stageSessions == 1 {
		return idleSession(), true
	}
	return h.second, h.known
}

func TestReceiptNudgeReobservesMissingReceiptBeforeSend(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		live  proto.Session
		known bool
		want  int
	}{
		{name: "receipt still missing", live: proto.Session{State: proto.StateIdle}, known: true, want: 1},
		{name: "waiting for the user", live: proto.Session{State: proto.StateNeedsYou}, known: true},
		{name: "open interaction", live: proto.Session{State: proto.StateIdle, PendingInteractions: 1}, known: true},
		{name: "usage limit", live: proto.Session{State: proto.StateIdle, TurnError: "rate limited", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}, known: true},
		{name: "unreadable", live: proto.Session{State: proto.StateIdle}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := stoppedStagePipeline(t, now)
			tc.live.MachineID, tc.live.SessionID = "box", "s1"
			h := &changingNudgeSession{
				selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p)},
				second:       []proto.Session{tc.live}, known: tc.known,
			}
			if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil || h.sendCount() != tc.want || h.stageSessions != 2 {
				t.Fatalf("reminder: error=%v sends=%d observations=%d", err, h.sendCount(), h.stageSessions)
			}
		})
	}
}

func TestArchivedPipelineRejectsReviewBeforeReplay(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State, p.ArchivedAt = assistantwire.RolePipelineCancelled, now
	p.Reworks = []assistantwire.RolePipelineRework{{RequestKey: "old-rework"}}
	for _, verdict := range []string{"accepted", "rework", "cancelled", "needs_user"} {
		plan := PlanTaskReview(p, verdict, "", nil, "old-rework", now)
		if plan.RefusalError() == nil || plan.Next != nil || plan.Sync.Dispatch {
			t.Fatalf("%s permitted archived review: %+v", verdict, plan)
		}
	}
}

func TestTaskReopenWaitsForTheOriginalClaimToSettle(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.Delivery = &assistantwire.RoleStageDelivery{Key: "original-start"}
	if changed, _ := syncTaskLifecycleSnapshot(p, TaskReviewClosed, now); !changed || p.Delivery == nil || p.State != assistantwire.RolePipelineCancelled {
		t.Fatalf("closure erased the original claim: %+v", p)
	}
	if changed, _ := syncTaskLifecycleSnapshot(p, TaskReviewReopened, now.Add(time.Second)); !changed || !HasPendingRecovery(p) ||
		p.Delivery == nil || p.State != assistantwire.RolePipelineCancelled {
		t.Fatalf("reopen did not retain the in-flight claim: %+v", p)
	}
	p.Delivery = nil
	if changed, _ := syncTaskLifecycleSnapshot(p, TaskReviewReopened, now.Add(2*time.Second)); !changed || HasPendingRecovery(p) || p.State != assistantwire.RolePipelineRunning {
		t.Fatalf("reopen did not finish after claim settlement: %+v", p)
	}
}
