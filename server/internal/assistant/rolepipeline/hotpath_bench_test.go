package rolepipeline

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The benchmarks cover the role pipeline rules that run per task creation, per stage receipt,
// per to-do projection and per stage dispatch: normalization, receipt decisions (linear and
// parallel seats), summary hydration with bound sessions, rework finding merging, and stage
// prompt rendering.

var benchTime = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

var benchHead = strings.Repeat("a", 40)

func benchRoles() []assistantwire.CollaborationRole {
	return []assistantwire.CollaborationRole{
		FromTier("codeinsight", assistantwire.ModelTier{Launcher: "claude", DisplayName: "Code Insight"}),
		FromTier("dev", assistantwire.ModelTier{Launcher: "isoline-claude", DisplayName: "Developer"}),
		FromTier("review", assistantwire.ModelTier{Launcher: "claude", DisplayName: "Reviewer"}),
		FromTier("qa", assistantwire.ModelTier{Launcher: "codex", DisplayName: "QA"}),
	}
}

func benchStartRequest(parallel bool) assistantwire.RolePipelineStartRequest {
	maxRework := 2
	if !parallel {
		return assistantwire.RolePipelineStartRequest{
			MaxReworkRounds: &maxRework,
			Stages: []assistantwire.RolePipelineStage{
				{Role: "@codeinsight", Kind: assistantwire.RoleStageInvestigate, Prompt: "find the failing path"},
				{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "fix the retry counter"},
				{Role: "@review", Kind: assistantwire.RoleStageReview, Prompt: "check the commit"},
			},
		}
	}
	return assistantwire.RolePipelineStartRequest{
		MaxReworkRounds: &maxRework,
		Stages: []assistantwire.RolePipelineStage{
			{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "fix the retry counter"},
			{Role: "@review", Kind: assistantwire.RoleStageReview, ParallelRoles: []assistantwire.CollaborationRoleSlug{"@review", "@qa"}, Prompt: "verify the commit"},
		},
	}
}

func benchPipeline(tb testing.TB, parallel bool) *assistantwire.RolePipeline {
	tb.Helper()
	p, err := Normalize("todo_bench", "Benchmark pipeline", benchStartRequest(parallel), 2, benchTime, benchRoles())
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

func BenchmarkNormalize(b *testing.B) {
	roles := benchRoles()
	for _, tc := range []struct {
		name     string
		parallel bool
	}{
		{"linear-3", false},
		{"parallel-2", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchStartRequest(tc.parallel)
			b.ReportAllocs()
			for b.Loop() {
				p, err := Normalize("todo_bench", "Benchmark pipeline", req, 2, benchTime, roles)
				if err != nil || len(p.Stages) != len(req.Stages) {
					b.Fatalf("Normalize: %v, stages=%v", err, p)
				}
			}
		})
	}
}

func BenchmarkDecide(b *testing.B) {
	b.Run("linear/accepted", func(b *testing.B) {
		p := benchPipeline(b, false)
		receipt := assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone,
			ArtifactRef: "artifacts/findings.md", Summary: "the retry loop never resets",
		}
		b.ReportAllocs()
		for b.Loop() {
			doc := *p
			dec, err := Decide(&doc, receipt, benchTime.Add(time.Minute))
			if err != nil || !dec.Accepted || doc.Current != 1 {
				b.Fatalf("Decide = %+v, %v, current=%d", dec, err, doc.Current)
			}
		}
	})

	b.Run("review/rework", func(b *testing.B) {
		p := benchPipeline(b, false)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "artifacts/findings.md", Summary: "found it",
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Summary: "fixed the retry counter",
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		receipt := assistantwire.RolePipelineReceipt{
			StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Verdict: assistantwire.RoleVerdictChanges,
			Findings: []string{"the error path still leaks", "missing regression test"},
		}
		wantRounds := p.ReworkRounds + 1
		b.ReportAllocs()
		for b.Loop() {
			doc := *p
			doc.Attempts = p.Attempts[:len(p.Attempts):len(p.Attempts)]
			doc.Reworks = p.Reworks[:len(p.Reworks):len(p.Reworks)]
			dec, err := Decide(&doc, receipt, benchTime.Add(time.Minute))
			if err != nil || !dec.Accepted || !dec.Rework || doc.Current != 1 || doc.ReworkRounds != wantRounds {
				b.Fatalf("Decide = %+v, %v, current=%d rounds=%d", dec, err, doc.Current, doc.ReworkRounds)
			}
		}
	})

	b.Run("parallel/seat", func(b *testing.B) {
		p := benchPipeline(b, true)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Summary: "fixed the retry counter",
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		stages := make([]assistantwire.RolePipelineStage, len(p.Stages))
		seats := make([]assistantwire.RolePipelineVerifySeat, len(p.Stages[1].VerifySeats))
		receipt := assistantwire.RolePipelineReceipt{
			StageIndex: 1, Kind: assistantwire.RoleReceiptDone, SeatRole: "@review", Head: benchHead,
			Verdict: assistantwire.RoleVerdictPass, Summary: "looks good",
		}
		b.ReportAllocs()
		for b.Loop() {
			copy(stages, p.Stages)
			copy(seats, p.Stages[1].VerifySeats)
			stages[1].VerifySeats = seats
			doc := *p
			doc.Stages = stages
			doc.Attempts = p.Attempts[:len(p.Attempts):len(p.Attempts)]
			dec, err := Decide(&doc, receipt, benchTime.Add(time.Minute))
			if err != nil || !dec.Accepted || !dec.Waiting {
				b.Fatalf("Decide = %+v, %v", dec, err)
			}
		}
	})
}

func BenchmarkSummary(b *testing.B) {
	linear := benchPipeline(b, false)
	if _, err := Decide(linear, assistantwire.RolePipelineReceipt{
		StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "artifacts/findings.md", Summary: "found it",
	}, benchTime); err != nil {
		b.Fatal(err)
	}
	if _, err := Decide(linear, assistantwire.RolePipelineReceipt{
		StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Summary: "fixed the retry counter",
	}, benchTime); err != nil {
		b.Fatal(err)
	}
	linear.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 2, MachineID: "box", SessionID: "review"}}
	parallel := benchPipeline(b, true)
	if _, err := Decide(parallel, assistantwire.RolePipelineReceipt{
		StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Summary: "fixed the retry counter",
	}, benchTime); err != nil {
		b.Fatal(err)
	}

	b.Run("summary-of/linear", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			sum := SummaryOf(linear)
			if len(sum.Stages) != len(linear.Stages) || sum.EffectiveState != assistantwire.RolePipelineEffectiveStateRunning {
				b.Fatalf("SummaryOf = %+v", sum)
			}
		}
	})
	b.Run("summary-of/parallel", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			sum := SummaryOf(parallel)
			if len(sum.Stages) != len(parallel.Stages) || len(sum.Stages[1].VerifySeats) != 2 {
				b.Fatalf("SummaryOf = %+v", sum)
			}
		}
	})
	for _, sessions := range []int{1, 200} {
		b.Run("with-facts/sessions="+strconv.Itoa(sessions), func(b *testing.B) {
			agents := make([]proto.Session, sessions)
			for i := range agents {
				agents[i] = proto.Session{MachineID: "box", SessionID: "other-" + strconv.Itoa(i), State: proto.StateWorking}
			}
			agents[sessions-1] = proto.Session{MachineID: "box", SessionID: "review", State: proto.StateWorking}
			b.ReportAllocs()
			for b.Loop() {
				sum := SummaryWithFacts(linear, agents, benchTime, TaskFacts{})
				if sum == nil || sum.EffectiveState != assistantwire.RolePipelineEffectiveStateRunning {
					b.Fatalf("SummaryWithFacts = %+v", sum)
				}
			}
		})
	}
}

func BenchmarkMergeVerifyRework(b *testing.B) {
	seats := []assistantwire.RolePipelineVerifySeat{
		{Role: "@review", State: assistantwire.RolePipelineSeatStateChanges, Summary: "the error path still leaks",
			Findings: []string{"the error path still leaks", "missing regression test", strings.Repeat("the retry guard can panic after a reset; ", 20)}},
		{Role: "@qa", State: assistantwire.RolePipelineSeatStateChanges, Summary: "missing regression test",
			Findings: []string{"Missing regression test", "the error path still leaks"}},
		{Role: "@sec", State: assistantwire.RolePipelineSeatStateFailed, Summary: "verification did not complete"},
	}
	if findings, summary := MergeVerifyRework(seats); len(findings) == 0 || summary == "" {
		b.Fatalf("prepared seats merged to %v %q", findings, summary)
	}
	b.ReportAllocs()
	for b.Loop() {
		findings, summary := MergeVerifyRework(seats)
		if len(findings) != 4 || summary == "" {
			b.Fatalf("MergeVerifyRework = %v, %q", findings, summary)
		}
	}
}

func BenchmarkStageMessage(b *testing.B) {
	notes := strings.Repeat("The retry counter must reset after a successful attempt. ", 40)
	b.Run("linear/rework", func(b *testing.B) {
		p := benchPipeline(b, false)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "artifacts/findings.md", Summary: "found it",
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Summary: "fixed the retry counter",
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Verdict: assistantwire.RoleVerdictChanges,
			Findings: []string{"the error path still leaks", "missing regression test"},
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			msg := StageMessage(p, 1, "en", "Fix the failing retry test", notes)
			if msg == "" || !strings.Contains(msg, "the error path still leaks") {
				b.Fatalf("StageMessage = %q", msg)
			}
		}
	})
	b.Run("parallel/seat", func(b *testing.B) {
		p := benchPipeline(b, true)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: benchHead, Summary: "fixed the retry counter",
		}, benchTime); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			msg := StageMessage(p, 1, "en", "Fix the failing retry test", notes)
			if msg == "" || !strings.Contains(msg, "@review") {
				b.Fatalf("StageMessage = %q", msg)
			}
		}
	})
}
