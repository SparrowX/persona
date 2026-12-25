package permconfirm_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The benchmarks cover the permission-confirmation policy that runs for every task preview and
// start: evaluating a resolved target, validating the confirmed start, hashing plan revisions,
// comparing the owner's confirmed preview with the fresh review, and finding the continuation
// decision among a to-do's decisions.

func benchClaudeLaunch(mode string) (assistantwire.ResolvedLaunchWire, models.StartAgent) {
	launch := assistantwire.ResolvedLaunchWire{
		Preset: "dev", PresetDisplayName: "Developer", LegacyLauncher: "claude", Runtime: "claude",
		Host: proto.EngineHerdr, LegacyMode: mode,
	}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	return launch, fit
}

func benchPreview(index int) assistantwire.TaskPermissionPreview {
	return assistantwire.TaskPermissionPreview{
		Requested: proto.ModeBypass, Effective: proto.ModeBypass, Source: "role", Revision: fmt.Sprintf("rev-%04d", index),
		AllowedModes: []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass},
		Machine:      "box", RoleHandle: "dev", RoleLabel: "Developer", Workspace: "/code/app",
		Launcher: "claude", Host: proto.EngineHerdr, Agent: "claude",
	}
}

func BenchmarkEvaluateResolvedPermission(b *testing.B) {
	for _, tc := range []struct {
		name, taskPerm, taskCap, mode string
	}{
		{"full/bypass", proto.ModeBypass, "full", proto.ModeBypass},
		{"workspace/default", proto.ModeDefault, "workspace", proto.ModeDefault},
	} {
		b.Run(tc.name, func(b *testing.B) {
			launch, fit := benchClaudeLaunch(tc.mode)
			taskPermission := func() string { return proto.ModeDefault }
			agentManaged := func() bool { return false }
			b.ReportAllocs()
			for b.Loop() {
				var p assistantwire.TaskPermissionPreview
				permconfirm.EvaluateResolvedPermission(&p, "box", proto.EngineHerdr, launch, fit, false, false, false,
					tc.taskPerm, tc.taskCap, "", "", "", proto.ModeDefault, nil, taskPermission, agentManaged)
				if p.Reason != "" || p.Effective != tc.taskPerm || len(p.AllowedModes) == 0 {
					b.Fatalf("preview = %+v, want effective %q", p, tc.taskPerm)
				}
			}
		})
	}
}

func BenchmarkValidateTaskPermissionStart(b *testing.B) {
	launch, fit := benchClaudeLaunch(proto.ModeBypass)
	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "box", proto.EngineHerdr, launch, fit, false, false, false,
		proto.ModeBypass, "full", "", "", "", proto.ModeDefault, nil,
		func() string { return proto.ModeDefault }, func() bool { return false })
	permconfirm.FillTarget(&p, "box", proto.EngineHerdr, launch, fit)
	p.Workspace, p.Revision = "/code/app", "rev-0001"
	if err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModeBypass, "", "box", proto.EngineHerdr,
		"/code/app", "", launch, fit); err != nil {
		b.Fatalf("prepared preview does not validate: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModeBypass, "", "box", proto.EngineHerdr,
			"/code/app", "", launch, fit); err != nil {
			b.Fatalf("ValidateTaskPermissionStart: %v", err)
		}
	}
}

func BenchmarkRevision(b *testing.B) {
	preview := benchPreview(1)
	snapshot := []any{preview, "Fix the failing retry test",
		strings.Repeat("Fix the retry counter reset and add a regression test. ", 20),
		"/code/app", nil, "workspace", nil, ""}
	want := permconfirm.Revision(snapshot)
	if want == "" {
		b.Fatal("Revision returned an empty token")
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := permconfirm.Revision(snapshot); got != want {
			b.Fatalf("Revision = %q, want %q", got, want)
		}
	}
}

func BenchmarkCheckConfirmedReview(b *testing.B) {
	for _, n := range []int{1, 8, 64} {
		b.Run(fmt.Sprintf("tasks=%d", n), func(b *testing.B) {
			submitted := make([]assistantwire.TaskPermissionPreview, n)
			fresh := make([]assistantwire.TaskPermissionPreview, n)
			for i := range n {
				submitted[i], fresh[i] = benchPreview(i), benchPreview(i)
			}
			if err := permconfirm.CheckConfirmedReview(submitted, fresh, n, 0, false); err != nil {
				b.Fatalf("prepared review rejected: %v", err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := permconfirm.CheckConfirmedReview(submitted, fresh, n, 0, false); err != nil {
					b.Fatalf("CheckConfirmedReview: %v", err)
				}
			}
		})
	}
}

func BenchmarkFindContinuationDecision(b *testing.B) {
	linked := time.Unix(100, 0).UTC()
	asked := linked.Add(10 * time.Second)
	decided := asked.Add(5 * time.Second)
	scopeAt := decided.Add(5 * time.Second)
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("decisions=%d", n), func(b *testing.B) {
			rows := make([]db.TodoDecisionRow, n)
			for i := range rows {
				rows[i] = db.TodoDecisionRow{
					ID: fmt.Sprintf("dec_%04d", i), TodoID: "todo_1", GrantsExecute: true, Source: db.DecisionCard,
					SourceMachine: "box", SourceSession: "s1", CreatedAt: linked.Add(time.Duration(i+1) * time.Second),
					ExecutionMode: proto.ModeDefault,
				}
			}
			rows[n-1].ID = "dec_target"
			rows[n-1].CreatedAt = decided
			rows[n-1].SourceMessage = "ask:decision:" + asked.Format(time.RFC3339Nano)
			if got, ok := permconfirm.FindContinuationDecision(rows, "todo_1", "dec_target", "box", "s1",
				"ask:decision:", linked, scopeAt); !ok || got.ID != "dec_target" {
				b.Fatalf("prepared decision not found: %+v %v", got, ok)
			}
			b.ReportAllocs()
			for b.Loop() {
				got, ok := permconfirm.FindContinuationDecision(rows, "todo_1", "dec_target", "box", "s1",
					"ask:decision:", linked, scopeAt)
				if !ok || got.ID != "dec_target" {
					b.Fatalf("FindContinuationDecision = %+v, %v", got, ok)
				}
			}
		})
	}
}
