package agy_test

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

const (
	statusTestID      = "11111111-2222-4333-8444-555555555555"
	statusOtherTestID = "22222222-3333-4444-8555-666666666666"
	statusSwitchIdle  = "" +
		" Antigravity CLI\n\n" +
		"────────────────────────────────────────────────────────────\n" +
		">\n" +
		"────────────────────────────────────────────────────────────\n" +
		"Gemini 4 Neon high │ Ctx 0.0% 0/1.05M\n"
)

func TestAgyStatusCrossVerification(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, event, summary, text, want              string
		settled, notIdle, recent, advanced, readError bool
	}{
		{name: "settled", event: "Stop", settled: true, summary: "IDLE", text: "❯", want: proto.StatusDone},
		{name: "native idle", event: "Stop", settled: true, summary: "CASCADE_RUN_STATUS_IDLE", text: statusSwitchIdle, want: proto.StatusDone},
		{name: "advanced invocation", event: "PreInvocation", advanced: true, summary: "IDLE", text: ">", want: proto.StatusIdle},
		{name: "allow", event: "Stop", settled: true, summary: "IDLE", text: "Allow command?\n❯", want: proto.StatusBlocked, recent: true},
		{name: "options", event: "Stop", settled: true, summary: "IDLE", text: "Approve?\n❯ 1. Yes\n  2. No", want: proto.StatusBlocked},
		{name: "cancel", event: "Stop", settled: true, summary: "IDLE", text: "Esc to cancel\n❯", want: proto.StatusBlocked},
		{name: "working hooks", event: "PreInvocation", summary: "IDLE", text: "❯", want: proto.StatusBlocked},
		{name: "unsettled stop", event: "Stop", summary: "IDLE", text: "❯", want: proto.StatusBlocked},
		{name: "running summary", event: "Stop", settled: true, summary: "CASCADE_RUN_STATUS_RUNNING", text: "❯", want: proto.StatusBlocked},
		{name: "not fully idle", event: "Stop", settled: true, summary: "IDLE", notIdle: true, text: "❯", want: proto.StatusBlocked},
		{name: "historical prompt", event: "Stop", settled: true, summary: "IDLE", text: "Antigravity CLI\n>\nStill running", want: proto.StatusBlocked},
		{name: "read error", event: "Stop", settled: true, summary: "IDLE", text: "❯", readError: true, want: proto.StatusBlocked},
		{name: "recent send", event: "Stop", settled: true, summary: "IDLE", text: "❯", recent: true, want: proto.StatusWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blockedSince := now
			invSteps := 0
			if tc.advanced {
				blockedSince = now.Add(-time.Second)
				invSteps = 1
			}
			report := agy.NewHookStatusReport(statusTestID, tc.event, tc.settled, invSteps, now)
			got := agy.ResolveLiveStatus(proto.StatusBlocked, tc.recent, func() string {
				return agy.SelfHealBlocked(
					t.Context(),
					host.HerdrCore+":t1",
					statusTestID,
					report,
					blockedSince,
					func(_ context.Context, id string) bool {
						if id != statusTestID {
							t.Fatalf("summary conversation = %q", id)
						}
						return agy.SummaryStatusIdle(tc.summary, tc.notIdle, nil)
					},
					func(_ context.Context, _ string) (string, error) {
						if tc.readError {
							return "", errors.New("unreadable screen")
						}
						return tc.text, nil
					},
					func() bool { return true },
				)
			}, nil)
			if got != tc.want {
				t.Fatalf("ResolveLiveStatus = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAgyStatusSummaryDatabase(t *testing.T) {
	var resolver sqlitecli.Resolver
	sqliteProgram := func() (string, error) {
		return resolver.Resolve(sqlitecli.FallbackDirs(), time.Now(), exec.LookPath)
	}
	sqlite, err := sqliteProgram()
	if err != nil {
		t.Skipf("no sqlite3 here: %v", err)
	}
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	query := "CREATE TABLE conversation_summaries (conversation_id TEXT, status TEXT, not_fully_idle INTEGER);" +
		"INSERT INTO conversation_summaries VALUES ('" + statusTestID + "', 'IDLE', 0);"
	if out, err := exec.CommandContext(ctx, sqlite, filepath.Join(root, "conversation_summaries.db"), query).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v: %s", err, out)
	}
	if status, notIdle, err := agy.ReadSummaryStatus(ctx, sqliteProgram, root, statusTestID); err != nil || status != "IDLE" || notIdle {
		t.Fatalf("idle summary = %q, %v, %v", status, notIdle, err)
	}
	if status, notIdle, _ := agy.ReadSummaryStatus(ctx, sqliteProgram, root, statusOtherTestID); status != "" || !notIdle {
		t.Fatal("missing conversation must fail closed")
	}
}
