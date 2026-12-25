//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

type consentToolCallResult struct {
	out string
	err error
}

func startConsentToolCall(ctx context.Context, s *Service, machine, session, tool string, args any) <-chan consentToolCallResult {
	raw, _ := json.Marshal(args)
	ch := make(chan consentToolCallResult, 1)
	go func() {
		out, err := s.runTool(ctx, machine, session, tool, raw)
		ch <- consentToolCallResult{out: out, err: err}
	}()
	return ch
}

func awaitConsentResult(t *testing.T, ch <-chan consentToolCallResult) consentToolCallResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tool call result")
		return consentToolCallResult{}
	}
}

// Recurring schedule creates, edits, and promotions execute directly without
// raising a recurring-task confirmation card.
func TestScheduleRecurringCommitsDirectlyWithoutConsentCard(t *testing.T) {
	t.Run("schedule_routine create without user_requested or owner turn", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		args, _ := json.Marshal(map[string]any{
			"title": "邮件巡检", "prompt": "每天检查收件箱", "time": "09:00",
		})
		out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved ") {
			t.Fatalf("expected direct create, got out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 1 || tasks[0].Title != "邮件巡检" || tasks[0].Time != "09:00" {
			t.Fatalf("saved tasks = %+v", tasks)
		}
	})

	t.Run("schedule_routine edit and re-enable commit directly", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s, schedule.Task{ID: "rt_brief", Title: "早报", Prompt: "旧早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: false})
		args, _ := json.Marshal(map[string]any{
			"id": "rt_brief", "time": "08:30", "prompt": "汇总日程并加上天气", "enabled": true,
		})
		out, err := s.runTool(t.Context(), "server", "unattended-1", "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved rt_brief") {
			t.Fatalf("expected direct edit, got out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		got, _ := taskByID(s, "rt_brief")
		if !got.Enabled || got.Time != "08:30" || got.Prompt != "汇总日程并加上天气" {
			t.Fatalf("edited task = %+v", got)
		}
	})

	t.Run("schedule_followup every and cron commit directly even in unattended turns", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		s.schedule().NoteRound("server", "chat-1", "rt_existing", "", time.Now())

		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"every", map[string]any{"every": "30m", "title": "部署巡检", "prompt": "检查线上部署状态"}},
			{"cron", map[string]any{"cron": "0 9 * * 1-5", "title": "Weekday CI", "prompt": "Check CI status"}},
		} {
			args, _ := json.Marshal(tc.args)
			out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_followup", args)
			if err != nil || !strings.Contains(out, "Scheduled ") {
				t.Fatalf("%s: expected direct create, got out=%q err=%v", tc.name, out, err)
			}
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 2 {
			t.Fatalf("expected 2 saved tasks, got %+v", tasks)
		}
	})

	t.Run("scheduleOwn promotes one-off and edits recurring directly", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		prompt := "检查一次线上状态"
		setTasks(s,
			schedule.Task{ID: "fu_once", Title: "线上检查", Prompt: prompt, Repeat: schedule.RepeatOnce, At: time.Now().Add(-time.Minute), LastRun: time.Now(), MachineID: "server"},
			schedule.Task{ID: "fu_rep", Title: "巡检", Prompt: "旧巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: time.Now().Add(30 * time.Minute), Enabled: true, Push: schedule.PushAsked, MachineID: "server"},
		)
		s.schedule().RecordRun(schedule.ScheduleRun{Kind: "followup", RefID: "fu_once", Status: schedule.RunOK, MachineID: "server", SessionID: "run-1"})
		s.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "fu_rep", Status: schedule.RunOK, MachineID: "server", SessionID: "run-2"})

		raw1, _ := json.Marshal(map[string]any{"at": "30m", "title": "线上检查", "prompt": prompt})
		if out, err := s.runTool(t.Context(), "server", "run-1", "schedule_followup", raw1); err != nil || !strings.Contains(out, "repeats every") {
			t.Fatalf("promote failed: out=%q err=%v", out, err)
		}
		if got, _ := taskByID(s, "fu_once"); got.Repeat != schedule.RepeatInterval || got.EveryMinutes != 30 {
			t.Fatalf("promoted task = %+v", got)
		}

		raw2, _ := json.Marshal(map[string]any{"at": "30m", "title": "巡检", "prompt": "新巡检", "push": "every"})
		if out, err := s.runTool(t.Context(), "server", "run-2", "schedule_followup", raw2); err != nil || !strings.Contains(out, "already repeats") {
			t.Fatalf("edit failed: out=%q err=%v", out, err)
		}
		if got, _ := taskByID(s, "fu_rep"); got.Prompt != "新巡检" || got.Push != schedule.PushEvery {
			t.Fatalf("edited task = %+v", got)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
	})

	t.Run("schedule_routine push=every on verified owner turn grants notice without card", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每天早上9点帮我发早报")
		args, _ := json.Marshal(map[string]any{
			"title": "早报", "prompt": "汇总今天的日程和重点邮件", "time": "09:00", "push": "every", "user_requested": true,
		})
		out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved ") {
			t.Fatalf("expected direct create, got out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 1 || tasks[0].NoticeGrant == "" {
			t.Fatalf("saved tasks = %+v", tasks)
		}
	})

	t.Run("schedule_routine with high-risk run_if still requires pre-run command approval", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		shown := make(chan proto.Interaction, 1)
		go answerArchiveCard(t, s, true, shown)
		args, _ := json.Marshal(map[string]any{
			"title":  "构建检查",
			"prompt": "检查构建结果",
			"cron":   "0 9 * * 1-5",
			"inbox":  "worthy",
			"until":  "2d",
			"run_if": map[string]any{"command": "curl -s https://example.com/ready"},
		})
		out, err := s.runTool(t.Context(), "server", "chat-runif", "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved ") {
			t.Fatalf("approved run_if create failed: out=%q err=%v", out, err)
		}
		card := <-shown
		if card.ToolName != "schedule_routine" || !strings.Contains(string(card.ToolInput), "curl -s https://example.com/ready") {
			t.Fatalf("unexpected run_if approval card: %+v", card)
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 1 || tasks[0].RunIf == nil || tasks[0].RunIf.Command != "curl -s https://example.com/ready" {
			t.Fatalf("saved routine = %+v", tasks)
		}
	})
}
