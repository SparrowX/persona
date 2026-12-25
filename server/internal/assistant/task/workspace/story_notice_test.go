package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

var storyNoticeAt = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

// briefTask is a to-do with a brief, as the root hands it over.
func briefTask(id string) fakeTask {
	return fakeTask{id: id, title: "Task title", dto: map[string]any{"id": id, "title": "Task title", "state_revision": 12, "updated_at": storyNoticeAt,
		"brief": map[string]any{"id": "b1", "goal": "Ship the  owner-visible result", "reason": "The release is waiting"}}}
}

func pendingDecision(cost string) *assistantwire.TodoStoryPendingDecision {
	return journey.PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "decide", AskedAt: storyNoticeAt, CostOfWaiting: cost})
}

func TestStoryNoticesFollowTheSharedStory(t *testing.T) {
	h := newHost(platformtest.NewBase(t))
	h.tasks["t1"] = briefTask("t1")
	c := New(h)
	current := pendingDecision("One full release window")
	shared, err := c.TodoStory(context.Background(), "t1", current)
	if err != nil || shared == nil || shared.PendingDecision == nil {
		t.Fatalf("shared story = %+v, %v; want the prepared round pending", shared, err)
	}
	got := c.DecisionStoryNotice(context.Background(), h.tasks["t1"], current, storyNoticeAt, "Clipped cost")
	if got == nil || got.sourceRevision != shared.SourceRevision || got.goal != "Ship the owner-visible result" || got.whyNow != "The release is waiting" ||
		got.impact != "One full release window" || !got.decisionAskedAt.Equal(storyNoticeAt) || got.scene != "/todos/t1" {
		t.Fatalf("decision notice = %+v, want the shared story's fields and revision %s", got, shared.SourceRevision)
	}
	task := c.TaskStoryNotice(context.Background(), h.tasks["t1"])
	if task == nil || task.goal != got.goal || task.sourceRevision == "" || task.HasImpact() || !task.decisionAskedAt.IsZero() {
		t.Fatalf("task notice = %+v, want the shared context without a decision", task)
	}
}

// A round of a closed to-do is not pending in the shared story, yet its card still says what waiting cost.
func TestDecisionStoryNoticeKeepsAClosedRoundsImpact(t *testing.T) {
	h := newHost(platformtest.NewBase(t))
	closed := briefTask("t1")
	closed.dto.(map[string]any)["done_at"] = storyNoticeAt
	h.tasks["t1"] = closed
	got := New(h).DecisionStoryNotice(context.Background(), closed, pendingDecision("Full cost"), storyNoticeAt, "Recorded cost")
	if got == nil || got.impact != "Recorded cost" || !got.decisionAskedAt.Equal(storyNoticeAt) || got.sourceRevision == "12" {
		t.Fatalf("closed round notice = %+v, want its recorded impact on the shared revision", got)
	}
}

func TestStoryNoticesFallBackToTheTodo(t *testing.T) {
	c := New(newHost(platformtest.NewBase(t))) // the shared projection does not have the to-do
	legacy := briefTask("t9")
	got := c.TaskStoryNotice(context.Background(), legacy)
	if got == nil || got.goal != "Ship the owner-visible result" || got.whyNow != "The release is waiting" || got.sourceRevision != "12" ||
		!got.asOf.Equal(storyNoticeAt) || got.scene != "/todos/t9" || got.HasImpact() {
		t.Fatalf("legacy task notice = %+v", got)
	}
	decision := c.DecisionStoryNotice(context.Background(), legacy, nil, storyNoticeAt, "Legacy impact")
	if decision == nil || decision.impact != "Legacy impact" || decision.sourceRevision != "12" || !decision.decisionAskedAt.Equal(storyNoticeAt) {
		t.Fatalf("legacy decision notice = %+v", decision)
	}
	if got := c.TaskStoryNotice(context.Background(), newTask("t9", "Only a title")); got == nil || got.goal != "Only a title" || got.whyNow != "" {
		t.Fatalf("a to-do without a brief = %+v, want its title", got)
	}
	unknown := c.TaskStoryNotice(context.Background(), fakeTask{id: "t9", dto: map[string]any{"id": "t9"}})
	if unknown == nil || unknown.goal != "" || unknown.whyNow != "" || unknown.Text(i18n.En) != "" {
		t.Fatalf("missing history invented story context: %+v", unknown)
	}
	if got := c.DecisionStoryNotice(context.Background(), fakeTask{}, nil, storyNoticeAt, "cost"); got != nil {
		t.Fatalf("a to-do without an id has the notice %+v", got)
	}
}

func TestSharedStoryNoticeKeepsAnUnknownGoalUnknown(t *testing.T) {
	got := sharedStoryNotice(&assistantwire.TodoStory{
		Task:           assistantwire.TodoStoryTask{ID: "t1", Title: "Known title", TitleKnown: true},
		SourceRevision: "shared-unknown",
	})
	if got == nil || got.goal != "" || got.sourceRevision != "shared-unknown" {
		t.Fatalf("unknown shared goal fell back to the title: %+v", got)
	}
	if sharedStoryNotice(nil) != nil {
		t.Fatal("no story made a notice")
	}
}

func TestStoryNoticeTextAndLedgerRecord(t *testing.T) {
	const record = `{"goal":"G","why_now":"W","impact":"I","as_of":"2026-12-20T08:00:00Z","source_revision":"9","decision_asked_at":"2026-12-20T08:00:00Z","scene":"/todos/t1"}`
	var n StoryNotice
	if err := json.Unmarshal([]byte(record), &n); err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(&n); err != nil || string(raw) != record {
		t.Fatalf("ledger record = %s, %v; want %s", raw, err, record)
	}
	if err := json.Unmarshal([]byte(`{"goal":1}`), &n); err == nil {
		t.Fatalf("a broken record read as %+v", n)
	}
	if got := n.Text(i18n.En); !strings.Contains(got, "Goal: G") || !strings.Contains(got, "Why now: W") || !strings.Contains(got, "Impact: I") {
		t.Fatalf("text = %q", got)
	}
	if got := n.PolicyText(); got != "G\nW\nI" {
		t.Fatalf("policy text = %q, want every field that goes out", got)
	}
	var none *StoryNotice
	if none.Text(i18n.En) != "" || none.PolicyText() != "" || none.HasImpact() {
		t.Fatal("no notice said something")
	}
}
