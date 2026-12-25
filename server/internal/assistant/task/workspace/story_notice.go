package workspace

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// storyNoticeMaxRunes bounds each line of context a notification repeats from the story.
const storyNoticeMaxRunes = 160

// StoryNotice is what a notification about a to-do repeats of its shared story: a read-only projection, not a second
// story contract. Nothing changes one once it is made, so copies of an ask may share it. A nil notice says nothing.
type StoryNotice struct {
	goal, whyNow, impact string
	asOf                 time.Time
	sourceRevision       string
	decisionAskedAt      time.Time
	scene                string
}

// storyNoticeRecord is a notice as the acceptance ledger keeps it with its ask.
type storyNoticeRecord struct {
	Goal            string    `json:"goal,omitempty"`
	WhyNow          string    `json:"why_now,omitempty"`
	Impact          string    `json:"impact,omitempty"`
	AsOf            time.Time `json:"as_of,omitzero"`
	SourceRevision  string    `json:"source_revision,omitempty"`
	DecisionAskedAt time.Time `json:"decision_asked_at,omitzero"`
	Scene           string    `json:"scene"`
}

// MarshalJSON writes the notice's ledger record.
func (n StoryNotice) MarshalJSON() ([]byte, error) {
	return json.Marshal(storyNoticeRecord{Goal: n.goal, WhyNow: n.whyNow, Impact: n.impact, AsOf: n.asOf,
		SourceRevision: n.sourceRevision, DecisionAskedAt: n.decisionAskedAt, Scene: n.scene})
}

// UnmarshalJSON reads the notice back from its ledger record.
func (n *StoryNotice) UnmarshalJSON(raw []byte) error {
	var r storyNoticeRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	*n = StoryNotice{goal: r.Goal, whyNow: r.WhyNow, impact: r.Impact, asOf: r.AsOf,
		sourceRevision: r.SourceRevision, decisionAskedAt: r.DecisionAskedAt, scene: r.Scene}
	return nil
}

// TaskStoryNotice is the notice of task's current story. The task's own title and brief stand in only when the shared
// projection cannot be read or does not have the task.
func (c *Component) TaskStoryNotice(ctx context.Context, task TraceTask) *StoryNotice {
	if shared, err := c.TodoStory(ctx, task.ID()); err == nil {
		if notice := sharedStoryNotice(shared); notice != nil {
			return notice
		}
	}
	return legacyStoryNotice(task)
}

// DecisionStoryNotice is the notice of a decision asked at askedAt. Current is its just-prepared round, given to the
// route's builder before the round's durable claim is readable; the Web route then reads the same round from the ledger.
func (c *Component) DecisionStoryNotice(ctx context.Context, task TraceTask, current *assistantwire.TodoStoryPendingDecision,
	askedAt time.Time, costOfWaiting string) *StoryNotice {
	if shared, err := c.TodoStory(ctx, task.ID(), current); err == nil {
		if notice := sharedStoryNotice(shared); notice != nil {
			// A resolved or closed legacy round is not pending in the shared projection: keep its recorded impact beside
			// the shared revision and fields.
			if current != nil && notice.decisionAskedAt.IsZero() {
				notice.decision(askedAt, costOfWaiting)
			}
			return notice
		}
	}
	notice := legacyStoryNotice(task)
	if notice != nil {
		notice.decision(askedAt, costOfWaiting)
	}
	return notice
}

// sharedStoryNotice is the only mapping from the shared story. An unknown goal stays unknown: the title does not stand
// in for it, and the pending decision is the one of the revision the Web shows.
func sharedStoryNotice(shared *assistantwire.TodoStory) *StoryNotice {
	if shared == nil || strings.TrimSpace(string(shared.Task.ID)) == "" {
		return nil
	}
	out := &StoryNotice{asOf: shared.AsOf.UTC(), sourceRevision: shared.SourceRevision, scene: deeplink.Todo(string(shared.Task.ID))}
	if shared.Goal.Known {
		out.goal = storyNoticeLine(shared.Goal.Text)
	}
	if shared.Origin.Known {
		out.whyNow = storyNoticeLine(shared.Origin.Reason)
	}
	if pending := shared.PendingDecision; pending != nil {
		out.decision(pending.AskedAt, pending.Ask.CostOfWaiting)
	}
	return out
}

// legacyStoryNotice reads the notice from the to-do itself: its brief, else its title.
func legacyStoryNotice(task TraceTask) *StoryNotice {
	if strings.TrimSpace(task.ID()) == "" {
		return nil
	}
	out := &StoryNotice{goal: storyNoticeLine(task.Title()), scene: deeplink.Todo(task.ID())}
	todo, err := journey.DecodeTodo(task.DTO())
	if err != nil {
		return out
	}
	out.asOf = todo.UpdatedAt.UTC()
	if todo.StateRevision != 0 {
		out.sourceRevision = strconv.FormatInt(todo.StateRevision, 10)
	}
	if todo.Brief != nil {
		if goal := storyNoticeLine(todo.Brief.Goal); goal != "" {
			out.goal = goal
		}
		out.whyNow = storyNoticeLine(todo.Brief.Reason)
	}
	return out
}

func storyNoticeLine(text string) string {
	return textfmt.Clip(textfmt.OneLine(strings.TrimSpace(text)), storyNoticeMaxRunes)
}

func (n *StoryNotice) decision(askedAt time.Time, costOfWaiting string) {
	n.impact, n.decisionAskedAt = storyNoticeLine(costOfWaiting), askedAt.UTC()
}

// HasImpact says whether the notice already tells what waiting costs.
func (n *StoryNotice) HasImpact() bool { return n != nil && n.impact != "" }

// PolicyText is everything the notice would send out, for the outbound privacy check.
func (n *StoryNotice) PolicyText() string {
	if n == nil {
		return ""
	}
	return strings.Join([]string{n.goal, n.whyNow, n.impact}, "\n")
}

// Text is the notice's context lines. The ask, the recommendation and the actions stay in their own card fields, so
// the notice never becomes a second narrative.
func (n *StoryNotice) Text(l i18n.Lang) string {
	if n == nil {
		return ""
	}
	lines := make([]string, 0, 2)
	switch {
	case n.goal != "" && n.whyNow != "":
		lines = append(lines, i18n.T(l, "assistant-reports.story_goal_why", i18n.Args{"goal": n.goal, "why_now": n.whyNow}))
	case n.goal != "":
		lines = append(lines, i18n.T(l, "assistant-reports.story_goal", i18n.Args{"goal": n.goal}))
	case n.whyNow != "":
		lines = append(lines, i18n.T(l, "assistant-reports.story_why", i18n.Args{"why_now": n.whyNow}))
	}
	if n.impact != "" {
		lines = append(lines, i18n.T(l, "assistant-reports.story_impact", i18n.Args{"impact": n.impact}))
	}
	return strings.Join(lines, "\n")
}
