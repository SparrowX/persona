package rolepipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func reasonText(lang, key string) string {
	return i18n.T(i18n.Lang(lang), "assistant-role_pipeline."+key)
}

func TestHumanReasonPrecedenceAndSupervisorConsistency(t *testing.T) {
	now := time.Now().UTC()
	passed := func() *assistantwire.RolePipeline {
		p := testPipeline(t, 2)
		p.Current, p.State = 2, assistantwire.RolePipelineCompleted
		p.Attempts = []assistantwire.RolePipelineAttempt{{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Accepted: true,
			Verdict: assistantwire.RoleVerdictPass, Round: 1}}
		return p
	}
	cases := []struct {
		name       string
		doc        func() *assistantwire.RolePipeline
		facts      TaskFacts
		wantReason string
		wantAttn   assistantwire.RolePipelineAttentionState
		wantHandle assistantwire.RolePipelineHandlerKind
		wantAction []assistantwire.RolePipelineRecoveryAction
		noAction   []assistantwire.RolePipelineRecoveryAction
	}{
		{
			name: "completed beats stale handoff without supervisor",
			doc: func() *assistantwire.RolePipeline {
				p := passed()
				p.HandedOffToSupervisor, p.Supervisor = true, ""
				return p
			},
			facts:      TaskFacts{Lang: "en"},
			wantReason: "reason_completed",
			wantAttn:   assistantwire.RolePipelineAttentionStateTerminal,
		},
		{
			name: "cancelled beats stale handoff without supervisor",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.State = assistantwire.RolePipelineCancelled
				p.HandedOffToSupervisor, p.Supervisor = true, ""
				return p
			},
			facts:      TaskFacts{Lang: "en"},
			wantReason: "reason_cancelled",
			wantAttn:   assistantwire.RolePipelineAttentionStateTerminal,
		},
		{
			name: "closed beats stale handoff without supervisor",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.State, p.ClosedReason = assistantwire.RolePipelineCancelled, assistantwire.RolePipelineClosedTaskClosed
				p.HandedOffToSupervisor, p.Supervisor = true, ""
				return p
			},
			facts:      TaskFacts{Lang: "en"},
			wantReason: "reason_closed",
			wantAttn:   assistantwire.RolePipelineAttentionStateTerminal,
		},
		{
			name: "failed start beats stale handoff without supervisor",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.HandedOffToSupervisor, p.Supervisor = true, ""
				return p
			},
			facts:      TaskFacts{Lang: "en", StartFailed: true, StartFailedAt: now},
			wantReason: "reason_failed",
			wantAttn:   assistantwire.RolePipelineAttentionStateOwnerActionRequired,
			wantHandle: assistantwire.RolePipelineHandlerKindOwner,
		},
		{
			name: "task waiting beats stale handoff without supervisor",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.HandedOffToSupervisor, p.Supervisor = true, ""
				return p
			},
			facts:      TaskFacts{Lang: "en", Waiting: true},
			wantReason: "reason_task_waiting",
			wantAttn:   assistantwire.RolePipelineAttentionStateAutoProcessing,
			wantHandle: assistantwire.RolePipelineHandlerKindExternalWait,
		},
		{
			name: "open decision beats handoff",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.HandedOffToSupervisor, p.Supervisor = true, "supervisor"
				return p
			},
			facts:      TaskFacts{Lang: "en", DecisionOpen: true},
			wantReason: "reason_needs_user",
			wantAttn:   assistantwire.RolePipelineAttentionStateOwnerActionRequired,
			wantHandle: assistantwire.RolePipelineHandlerKindOwner,
		},
		{
			name: "handoff missing supervisor is reachable and blocks",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.HandedOffToSupervisor, p.Supervisor = true, ""
				return p
			},
			facts:      TaskFacts{Lang: "en"},
			wantReason: "reason_handoff_supervisor_missing",
			wantAttn:   assistantwire.RolePipelineAttentionStateOwnerActionRequired,
			wantHandle: assistantwire.RolePipelineHandlerKindOwner,
			wantAction: []assistantwire.RolePipelineRecoveryAction{
				assistantwire.RolePipelineRecoveryActionRetryStage,
				assistantwire.RolePipelineRecoveryActionArchive,
			},
			noAction: []assistantwire.RolePipelineRecoveryAction{
				assistantwire.RolePipelineRecoveryActionUnblock,
				assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
			},
		},
		{
			name: "handoff pending notification blocks",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.HandedOffToSupervisor, p.Supervisor = true, "supervisor"
				return p
			},
			facts:      TaskFacts{Lang: "en", SupervisorSession: "supervisor"},
			wantReason: "reason_handoff_supervisor_pending",
			wantAttn:   assistantwire.RolePipelineAttentionStateOwnerActionRequired,
			wantHandle: assistantwire.RolePipelineHandlerKindOwner,
			wantAction: []assistantwire.RolePipelineRecoveryAction{
				assistantwire.RolePipelineRecoveryActionUnblock,
				assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
			},
		},
		{
			name: "active handoff names the supervisor",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.HandedOffToSupervisor, p.Supervisor, p.HandoffNotifiedAt = true, "supervisor", now
				return p
			},
			facts:      TaskFacts{Lang: "en", SupervisorSession: "supervisor"},
			wantReason: "reason_handoff_supervisor",
			wantAttn:   assistantwire.RolePipelineAttentionStateAutoProcessing,
			wantHandle: assistantwire.RolePipelineHandlerKindSupervisor,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.doc()
			sum := SummaryWithFacts(p, nil, now, tc.facts)
			if got, want := sum.HumanReason, reasonText("en", tc.wantReason); got != want {
				t.Fatalf("HumanReason = %q, want %q", got, want)
			}
			if sum.AttentionState != tc.wantAttn {
				t.Fatalf("AttentionState = %q, want %q", sum.AttentionState, tc.wantAttn)
			}
			if tc.wantHandle != "" && (sum.Handler == nil || sum.Handler.Kind != tc.wantHandle) {
				t.Fatalf("Handler = %+v, want %q", sum.Handler, tc.wantHandle)
			}
			for _, action := range tc.wantAction {
				if !containsAction(sum.SuggestedActions, action) {
					t.Fatalf("suggested actions %v missing %q", sum.SuggestedActions, action)
				}
			}
			for _, action := range tc.noAction {
				if containsAction(sum.SuggestedActions, action) {
					t.Fatalf("suggested actions %v must not include %q", sum.SuggestedActions, action)
				}
			}
			// Every recommended action must be accepted by the recovery predicate.
			effective := sum.EffectiveState
			for _, action := range sum.SuggestedActions {
				if err := recoveryActionAllowed(p, action, tc.facts, "en"); err != nil {
					t.Fatalf("suggested %q refused by recovery: %v (effective=%s)", action, err, effective)
				}
			}
		})
	}
}

func containsAction(list []assistantwire.RolePipelineRecoveryAction, want assistantwire.RolePipelineRecoveryAction) bool {
	for _, action := range list {
		if action == want {
			return true
		}
	}
	return false
}

func TestStageReasonFormattingHasNoEmptyParentheses(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name      string
		mutate    func(*assistantwire.RolePipeline)
		lang      string
		want      string
		forbidden string
	}{
		{"invalid role en", func(p *assistantwire.RolePipeline) { p.Stages[0].Role = "" }, "en", "Stage 1 (Agent)", "()"},
		{"invalid role zh", func(p *assistantwire.RolePipeline) { p.Stages[0].Role = "bad role" }, "zh-Hans", "阶段 1（智能体）", "（）"},
		{"out of range current", func(p *assistantwire.RolePipeline) { p.Current = 99 }, "en", "Stage 1 (Agent)", "()"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.State = assistantwire.RolePipelineRunning
			tc.mutate(p)
			sum := SummaryWithFacts(p, nil, now, TaskFacts{Lang: tc.lang})
			if !strings.Contains(sum.HumanReason, tc.want) || strings.Contains(sum.HumanReason, tc.forbidden) {
				t.Fatalf("HumanReason = %q, want substring %q without %q", sum.HumanReason, tc.want, tc.forbidden)
			}
		})
	}
}

func TestReconcileProjectedSummaryTaskWaitingClearsLastFinding(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State = assistantwire.RolePipelineStateRework
	sum := SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en"})
	if sum.LastFinding == "" {
		t.Fatalf("rework summary should carry its reason as last finding: %+v", sum)
	}
	ReconcileProjectedSummaryIn(sum, assistantwire.TodoSummary{Section: assistantwire.TodoListSectionWaiting}, nil, "en")
	if sum.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting {
		t.Fatalf("EffectiveState = %s, want task_waiting", sum.EffectiveState)
	}
	if sum.LastFinding != "" {
		t.Fatalf("task_waiting reconcile kept LastFinding = %q", sum.LastFinding)
	}
	if sum.HumanReason != reasonText("en", "reason_task_waiting") {
		t.Fatalf("HumanReason = %q", sum.HumanReason)
	}
	// applyAttention agrees: task_waiting never puts its reason on the compact row.
	waiting := testPipeline(t, 2)
	waiting.State = assistantwire.RolePipelineRunning
	direct := SummaryWithFacts(waiting, nil, now, TaskFacts{Lang: "en", Waiting: true})
	if direct.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting || direct.LastFinding != "" {
		t.Fatalf("applyAttention task_waiting = %+v", direct)
	}
}
