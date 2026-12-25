package journey

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// storyReplayCases are recorded task snapshots replayed through the read-only story projection. Each case carries the
// facts the owner-facing narrative must never promote beyond the records that support them.
func storyReplayCases() []struct {
	name  string
	input Input
	check func(*testing.T, Input, *assistantwire.TodoStory)
} {
	base := func() Input {
		return Input{Now: t3.Add(2 * time.Hour), Todo: Todo{ID: "replay-task", Title: "Replay task", CreatedAt: t0, UpdatedAt: t1}}
	}
	failed := base()
	failed.Todo.DoneAt, failed.Todo.StartError = t1, "launcher unavailable"

	reopened := base()
	reopened.Todo.PlanID, reopened.Todo.PartOf, reopened.Todo.ReopenedAt = "plan-1", "parent-todo", t2
	reopened.Todo.Brief = &assistantwire.TodoJourneyBrief{ID: "brief-reopened", Goal: "Deliver the change", StartedBy: "owner",
		Request:  &assistantwire.TodoJourneyBriefRequest{Text: "Please finish the change", At: t0},
		Criteria: []string{"Change is verified"}, Result: &assistantwire.TodoJourneyBriefResult{At: t1, By: "judge", Verdict: "accepted",
			Criteria: []assistantwire.TodoJourneyBriefCriterion{{Criterion: "Change is verified", State: "met", ChangedAt: t1}}}}
	reopened.Todo.Supervision = &Supervision{DoneWhen: []string{"Change is verified"}, Criteria: []assistantwire.TodoJourneyCriterion{
		{Criterion: "Change is verified", State: "met", By: "agent:m/s", At: t1, Evidence: "Reported before reopen"}}}

	merged := base()
	merged.Todo.Stage, merged.Todo.StageDone = "deploy", true
	merged.Todo.Delivery = &assistantwire.TodoJourneyDelivery{State: "merged", At: t2}
	merged.Todo.PRStatus = &PRStatus{URL: "https://example.test/pr/7", Title: "Merge it", State: "merged", CheckedAt: t2}
	merged.Todo.Supervision = &Supervision{Progress: &assistantwire.TodoJourneyProgressReport{At: t3, Text: "Merged and live in production",
		Evidence: []string{"https://example.test/agent-report"}}}

	reported := base()
	reported.Todo.Supervision = &Supervision{DoneWhen: []string{"Service is live"}, Criteria: []assistantwire.TodoJourneyCriterion{
		{Criterion: "Service is live", State: "met", By: "agent:m/s", At: t2, Evidence: "Agent says it is live"}},
		Progress: &assistantwire.TodoJourneyProgressReport{At: t2, Text: "Deployed and fully verified", Evidence: []string{"https://example.test/report"}}}
	reported.Decisions = []Decision{{ID: "decision-agent", Question: "Rollout?", Choice: "Full", Source: "agent", CreatedAt: t1}}

	blocked := base()
	blocked.Blockers = []Blocker{{ID: "blocker-1", Kind: "external", TargetRef: "https://example.test/upstream", State: "active", CreatedAt: t2}}
	blocked.Decisions = []Decision{
		{ID: "decision-old", Question: "Scope?", Choice: "Wide", Source: "manual", CreatedAt: t0, SupersededBy: "decision-new"},
		{ID: "decision-new", Question: "Scope?", Choice: "Narrow", Source: "manual", CreatedAt: t1, SupersedesID: "decision-old"},
	}

	decision := base()
	decision.PendingDecisionKnown = true
	decision.PendingDecision = PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "decide", AskedAt: t2, Headline: "Choose scope",
		Question: "Wide or narrow?", WhyOwner: "Scope is the owner's call", Recommend: "Narrow",
		Options: []assistantwire.TodoDecisionOption{{Label: "Narrow", LeadsTo: "A smaller change ships"}, {Label: "Wide", LeadsTo: "More risk"}}})
	decision.AskWaiting, decision.AskAskedAt = true, t2

	// Real production state: the supervisor's accepted review closes the to-do (DoneAt set) before askConclusion writes
	// the cannot conclusion, so the owner-answerable round lives on a closed task.
	cannot := base()
	cannot.Todo.DoneAt, cannot.Todo.DoneBy = t2, "review"
	cannot.PendingDecisionKnown = true
	cannot.PendingDecision = PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "cannot", AskedAt: t3,
		Headline: "Could not deliver", Summary: "The upstream service is unavailable", Verdict: "Could not deliver"})
	cannot.AskWaiting, cannot.AskWaitingCannot, cannot.AskAskedAt = true, true, t3

	return []struct {
		name  string
		input Input
		check func(*testing.T, Input, *assistantwire.TodoStory)
	}{
		{name: "failed", input: failed, check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
			if story.Current.Status != "failed" || story.NextAction.Reason != assistantwire.TodoJourneyReasonStartFailed {
				t.Fatalf("failed replay = %+v / %+v", story.Current, story.NextAction)
			}
			if story.Goal.Known || story.Origin.Known || story.CriteriaKnown || story.BlockersKnown || story.PriorDecisionsKnown || story.PendingDecisionKnown {
				t.Fatalf("missing failed-task history was filled in: %+v", story)
			}
			if story.Current.DeliveryState != assistantwire.TodoStoryDeliveryUnknown || story.LatestChange == nil ||
				story.LatestChange.Code != assistantwire.TodoJourneyEventStartError || story.LatestChange.Verification != assistantwire.TodoStoryVerificationRecorded {
				t.Fatalf("failed replay delivery/latest = %+v / %+v", story.Current, story.LatestChange)
			}
		}},
		{name: "reopened", input: reopened, check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
			if story.Current.Status != "open" || story.LatestChange == nil || story.LatestChange.Code != assistantwire.TodoJourneyEventReopened {
				t.Fatalf("reopened replay = %+v / %+v", story.Current, story.LatestChange)
			}
			if len(story.Criteria) != 1 || story.Criteria[0].State != assistantwire.TodoStoryCriterionUnknown ||
				story.Criteria[0].Verification != assistantwire.TodoStoryVerificationUnknown {
				t.Fatalf("reopened replay reused a stale criterion: %+v", story.Criteria)
			}
			if !story.Goal.Known || story.Goal.Text != "Deliver the change" || !story.Origin.Known || len(story.Relations) == 0 {
				t.Fatalf("reopened brief facts = %+v / %+v / %+v", story.Goal, story.Origin, story.Relations)
			}
		}},
		{name: "merged but undeployed", input: merged, check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
			if story.Current.Status == "deployed" || story.Current.DeliveryState == "deployed" || story.Current.DeliveryState != "merged" {
				t.Fatalf("merged rendered as deployed: %+v", story.Current)
			}
			if story.LatestChange == nil || story.LatestChange.Code != assistantwire.TodoJourneyEventAgentProgress ||
				story.LatestChange.Verification != assistantwire.TodoStoryVerificationReported {
				t.Fatalf("agent wording changed merged change verification: %+v", story.LatestChange)
			}
			if story.LatestChange.Text != "Merged and live in production" {
				t.Fatalf("latest change text = %q", story.LatestChange.Text)
			}
		}},
		{name: "reported only", input: reported, check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
			if story.Current.Status != "open" || story.Current.DeliveryState != assistantwire.TodoStoryDeliveryUnknown {
				t.Fatalf("reported claim changed current state: %+v", story.Current)
			}
			if story.LatestChange == nil || story.LatestChange.Verification != assistantwire.TodoStoryVerificationReported ||
				story.LatestChange.Text != "Deployed and fully verified" {
				t.Fatalf("reported latest change = %+v", story.LatestChange)
			}
			if len(story.Criteria) != 1 || story.Criteria[0].State != "met" ||
				story.Criteria[0].Verification != assistantwire.TodoStoryVerificationReported {
				t.Fatalf("reported criterion = %+v", story.Criteria)
			}
			if len(story.PriorDecisions) != 1 || story.PriorDecisions[0].Verification != assistantwire.TodoStoryVerificationReported {
				t.Fatalf("reported decision = %+v", story.PriorDecisions)
			}
			for _, criterion := range story.Criteria {
				if criterion.Verification == assistantwire.TodoStoryVerificationVerified {
					t.Fatalf("reported claim became verified: %+v", criterion)
				}
			}
		}},
		{name: "blocked", input: blocked, check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
			if story.NextAction.Action != assistantwire.TodoJourneyActionUnblock || story.NextAction.Ref != "blocker-1" ||
				len(story.Blockers) != 1 || story.Blockers[0].ID != "blocker-1" || !story.BlockersKnown {
				t.Fatalf("blocked replay = %+v / %+v", story.NextAction, story.Blockers)
			}
			if len(story.PriorDecisions) != 2 || story.PriorDecisions[0].InEffect || !story.PriorDecisions[1].InEffect ||
				story.PriorDecisions[0].Verification != assistantwire.TodoStoryVerificationRecorded {
				t.Fatalf("blocked prior decisions = %+v", story.PriorDecisions)
			}
		}},
		{name: "decision pending", input: decision, check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
			if story.NextAction.Action != assistantwire.TodoJourneyActionAnswerDecision || story.PendingDecision == nil ||
				story.PendingDecision.Ask.Recommend != "Narrow" || len(story.PendingDecision.Ask.Options) != 2 {
				t.Fatalf("decision pending replay = %+v / %+v", story.NextAction, story.PendingDecision)
			}
			if !slices.ContainsFunc(story.NextAction.Evidence, func(evidence assistantwire.TodoStoryEvidence) bool {
				return evidence.Kind == assistantwire.TodoStoryEvidenceAsk && evidence.Ref == string(story.PendingDecision.AskID)
			}) {
				t.Fatalf("pending decision ask evidence missing: %+v", story.NextAction.Evidence)
			}
		}},
		{name: "cannot conclusion", input: cannot, check: func(t *testing.T, in Input, story *assistantwire.TodoStory) {
			if story.Current.Status != "closed" || story.PendingDecision == nil || story.PendingDecision.Ask.Outcome != "cannot" ||
				story.NextAction.Action != assistantwire.TodoJourneyActionAnswerDecision {
				t.Fatalf("closed cannot conclusion replay = %+v / %+v / %+v", story.Current, story.PendingDecision, story.NextAction)
			}
			if story.LatestChange == nil || story.LatestChange.Code != assistantwire.TodoJourneyEventDecisionAsked ||
				!slices.ContainsFunc(story.NextAction.Evidence, func(evidence assistantwire.TodoStoryEvidence) bool {
					return evidence.Kind == assistantwire.TodoStoryEvidenceAsk && evidence.Ref == string(story.PendingDecision.AskID)
				}) {
				t.Fatalf("cannot conclusion replay evidence = %+v / %+v", story.LatestChange, story.NextAction.Evidence)
			}
			// Answered or expired rounds are filtered by the host before the projection.
			cleared := in
			cleared.PendingDecision, cleared.PendingDecisionKnown, cleared.AskWaiting, cleared.AskWaitingCannot, cleared.AskAskedAt = nil, true, false, false, time.Time{}
			if answered := Build(cleared).Story; answered.PendingDecision != nil || answered.NextAction.Action != assistantwire.TodoJourneyActionClosed {
				t.Fatalf("answered or expired cannot conclusion exposed: %+v", answered)
			}
			// Scoped and extension reads withhold the decision details but keep the host's wait facts: the next action
			// stays answer_decision and no ask evidence or wording leaks.
			withheld := Input{Now: in.Now, Todo: in.Todo, PendingDecisionKnown: false, AskWaiting: true, AskWaitingCannot: true, AskAskedAt: t3}
			withheldStory := Build(withheld).Story
			if withheldStory.NextAction.Action != assistantwire.TodoJourneyActionAnswerDecision || withheldStory.PendingDecision != nil ||
				withheldStory.PendingDecisionKnown ||
				slices.ContainsFunc(withheldStory.NextAction.Evidence, func(evidence assistantwire.TodoStoryEvidence) bool {
					return evidence.Kind == assistantwire.TodoStoryEvidenceAsk
				}) || withheldStory.LatestChange != nil && withheldStory.LatestChange.Code == assistantwire.TodoJourneyEventDecisionAsked {
				t.Fatalf("withheld cannot conclusion replay = %+v / %+v", withheldStory.NextAction, withheldStory.LatestChange)
			}
			// An ordinary closed task never exposes a pending decision.
			ordinary := Input{Now: in.Now, Todo: Todo{ID: "ordinary-closed", Title: "Ordinary closed", CreatedAt: t0, UpdatedAt: t2, DoneAt: t2, DoneBy: "review"}}
			if plain := Build(ordinary).Story; plain.PendingDecision != nil || plain.NextAction.Action != assistantwire.TodoJourneyActionClosed {
				t.Fatalf("ordinary closed task exposed a pending decision: %+v", plain)
			}
		}},
	}
}

func TestBuildStoryReplayFixtures(t *testing.T) {
	for _, test := range storyReplayCases() {
		t.Run(test.name, func(t *testing.T) {
			story := Build(test.input).Story
			if story == nil {
				t.Fatal("story is missing")
			}
			if story.Task.ID != test.input.Todo.ID || story.Task.Title != test.input.Todo.Title || story.SourceRevision == "" || story.AsOf.IsZero() || story.AsOf.Location() != time.UTC {
				t.Fatalf("story identity/as-of/revision = %+v / %q / %v", story.Task, story.SourceRevision, story.AsOf)
			}
			for _, claim := range []string{string(story.Current.Status), string(story.Current.DeliveryState)} {
				if claim == "deployed" {
					t.Fatalf("story rendered a deployed verdict: %+v", story.Current)
				}
			}
			assertStoryEvidence(t, story)
			test.check(t, test.input, story)
		})
	}
}

func TestBuildStoryReplayRevisionIsStableAcrossReads(t *testing.T) {
	for _, test := range storyReplayCases() {
		t.Run(test.name, func(t *testing.T) {
			first := Build(test.input)
			secondInput := test.input
			secondInput.Now = secondInput.Now.Add(30 * time.Minute)
			second := Build(secondInput)
			if first.Story == nil || second.Story == nil || first.Story.SourceRevision != second.Story.SourceRevision {
				t.Fatalf("read clock changed source revision: %+v / %+v", first.Story, second.Story)
			}
			if first.NextAction.Action != second.NextAction.Action || first.Story.Current.Status != second.Story.Current.Status ||
				first.Story.Current.DeliveryState != second.Story.Current.DeliveryState {
				t.Fatalf("server-computed state drifted between reads: %+v / %+v", first.Story.Current, second.Story.Current)
			}
			if !second.Story.AsOf.Equal(secondInput.Now.UTC()) {
				t.Fatalf("as-of did not advance: %v", second.Story.AsOf)
			}
		})
	}
}

func TestBuildStoryReplayRevisionIgnoresZoneAndAskIdentity(t *testing.T) {
	zone := time.FixedZone("minus-five", -5*60*60)
	in := Input{Now: t3, Todo: Todo{ID: "zone-task", Title: "Zone", CreatedAt: t0, UpdatedAt: t1},
		PendingDecisionKnown: true, AskWaiting: true, AskAskedAt: t2.In(zone)}
	in.PendingDecision = PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "cannot", AskedAt: t2.In(zone),
		Headline: "Could not deliver", Verdict: "Could not deliver"})
	first := Build(in).Story
	if first.PendingDecision == nil {
		t.Fatal("cannot conclusion not exposed")
	}
	in.Todo.UpdatedAt, in.Todo.CreatedAt = t1.In(zone), t0.In(zone)
	second := Build(in).Story
	rendered := in
	rendered.PendingDecision = PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "cannot", AskedAt: t2,
		Headline: "Could not deliver", Question: "Translated question", Verdict: "Translated verdict", Summary: "Translated summary", Background: "Translated background"})
	third := Build(rendered).Story
	if first.SourceRevision != second.SourceRevision {
		t.Fatalf("input zone changed revision: %s / %s", first.SourceRevision, second.SourceRevision)
	}
	if first.SourceRevision != third.SourceRevision {
		t.Fatalf("presentation wording changed revision: %s / %s", first.SourceRevision, third.SourceRevision)
	}
	if first.PendingDecision.AskID == third.PendingDecision.AskID {
		t.Fatal("normalization erased the canonical ask identity")
	}
}
