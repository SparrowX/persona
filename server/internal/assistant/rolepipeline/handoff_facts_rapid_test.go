package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// factsDelivery is claimHost's delivery with the task's facts.
type factsDelivery struct {
	*claimDelivery
	facts TaskFacts
}

func (d *factsDelivery) TaskFactsFor(context.Context) TaskFacts { return d.facts }

// factsHost is claimHost with task facts, recording the receipts a handoff applies.
type factsHost struct {
	*claimHost
	delivery *factsDelivery
	receipts []assistantwire.RolePipelineReceipt
}

func (h *factsHost) Delivery(string) DeliveryHost { return h.delivery }
func (h *factsHost) Lang(context.Context) string  { return "en" }
func (h *factsHost) Logf(string, ...any)          {}
func (h *factsHost) ApplyReceipt(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, _ int64, _ time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	h.receipts = append(h.receipts, in)
	return nil, assistantwire.RolePipelineDecision{}, nil
}

// Whatever the task's facts, a stage handoff blocks the stage for the owner when the task cannot be read (a keyed
// recovery only reports it, and stays pending), stops without a trace when the task is not to be continued (done,
// cancelled, taken over and the like), and otherwise goes on to claim the stage's delivery.
func TestHandoffTaskFactsGateProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		facts := TaskFacts{ReadFailed: true}
		if !rapid.Bool().Draw(rt, "unreadable") {
			facts = TaskFacts{
				Done: rapid.Bool().Draw(rt, "done"), Cancelled: rapid.Bool().Draw(rt, "cancelled"),
				TakenOver: rapid.Bool().Draw(rt, "taken_over"), Superseded: rapid.Bool().Draw(rt, "superseded"),
				Closed: rapid.Bool().Draw(rt, "closed"), StartFailed: rapid.Bool().Draw(rt, "start_failed"),
				Waiting: rapid.Bool().Draw(rt, "waiting"), DecisionOpen: rapid.Bool().Draw(rt, "decision_open"),
				OwnerHeld: rapid.Bool().Draw(rt, "owner_held"),
			}
		}
		key := ""
		if rapid.Bool().Draw(rt, "keyed") {
			key = "retry-key"
		}
		p := testPipeline(t, 2)
		p.Current = 2
		p.Stages[2].Runtime = "claude"
		claims := &claimDelivery{}
		h := &factsHost{claimHost: &claimHost{dispatchTestHost: &dispatchTestHost{active: true, agent: "worker", session: "prior"},
			latest: Clone(p), claims: claims}}
		h.delivery = &factsDelivery{claimDelivery: claims, facts: facts}
		err := HandoffStageWithKey(context.Background(), h, "t1", p, p.Current, key)
		claimed := len(claims.targets) > 0
		switch {
		case facts.ReadFailed && key != "":
			if !errors.Is(err, ErrTaskFactsUnavailable) || claimed || len(h.receipts) != 0 {
				rt.Fatalf("keyed recovery of an unreadable task: err %v, claimed %v, receipts %+v", err, claimed, h.receipts)
			}
		case facts.ReadFailed:
			if !errors.Is(err, ErrTaskFactsUnavailable) || claimed || len(h.receipts) != 1 ||
				h.receipts[0].Kind != assistantwire.RoleReceiptBlocked || h.receipts[0].StageIndex != p.Current {
				rt.Fatalf("unreadable task: err %v, claimed %v, receipts %+v", err, claimed, h.receipts)
			}
		case factsBlockAuto(facts):
			if !errors.Is(err, ErrConflict) || claimed || len(h.receipts) != 0 {
				rt.Fatalf("task not to be continued (%+v): err %v, claimed %v, receipts %+v", facts, err, claimed, h.receipts)
			}
		default:
			if !claimed || len(h.receipts) != 0 {
				rt.Fatalf("nothing stops the handoff: err %v, claimed %v, receipts %+v", err, claimed, h.receipts)
			}
		}
	})
}
