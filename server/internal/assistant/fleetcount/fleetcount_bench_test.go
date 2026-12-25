package fleetcount_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcounttest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/domainkit/slot"
)

func benchFCMinute(tb testing.TB, m int) instant.Instant {
	tb.Helper()
	return instant.At(time.Date(2026, 11, 22, 9, m, 0, 0, time.UTC))
}

func benchFCRef(tb testing.TB, session string) agentref.Ref {
	tb.Helper()
	v, f := outcome.Unpack(agentref.ParseRef("mac", session))
	if any(f) != nil {
		tb.Fatalf("ParseRef(%q) failed: %v", session, f)
	}
	return v
}

func benchFCFleet(tb testing.TB) ([]fleetcount.Agent, []fleetcount.Card) {
	tb.Helper()
	states := []fleetcount.State{fleetcount.StateWorking(), fleetcount.StateNeedsYou(), fleetcount.StateFinished(), fleetcount.StateIdle()}
	roles := []fleetcount.Role{fleetcount.RoleWorker(), fleetcount.RoleAssistant()}
	lineages := []fleetcount.Lineage{fleetcount.LineageRoot(), fleetcount.LineageSubtask()}
	mutings := []fleetcount.Muting{fleetcount.MutingHeard(), fleetcount.MutingMuted()}
	visibilities := []fleetcount.Visibility{fleetcount.VisibilityListed(), fleetcount.VisibilityListed(), fleetcount.VisibilityQuiet(), fleetcount.VisibilityHiddenByDirectory()}
	standings := []fleetcount.CardStanding{fleetcount.CardStandingStands(), fleetcount.CardStandingForm(), fleetcount.CardStandingDisplayCopy()}
	holdings := []fleetcount.Holding{fleetcount.HoldingForTheOwner(), fleetcount.HoldingHeldByPersona(), fleetcount.HoldingHeldBySupervisor()}
	tellings := []fleetcount.Telling{fleetcount.TellingTold(), fleetcount.TellingUntold()}

	agents := make([]fleetcount.Agent, 0, 32)
	for i := range 32 {
		placement := fleetcount.PlacementOwnRow()
		if i > 0 && i%5 == 0 {
			placement = fleetcount.PlacementUnder(benchFCRef(tb, "s"+string(rune('a'+((i-1)%26)))+"0"))
		}
		vis := visibilities[i%len(visibilities)]
		state := states[i%len(states)]
		if i%3 == 0 {
			state = fleetcount.StateNeedsYou()
		}
		since := opt.Some(benchFCMinute(tb, i%20))
		if i%7 == 0 {
			since = opt.None[instant.Instant]()
		}
		a, f := outcome.Unpack(fleetcount.NewAgentBuilder(benchFCRef(tb, "s"+string(rune('a'+(i%26)))+"0"), fleetcounttest.Slot(i)).
			State(state, since, benchFCMinute(tb, i%20)).
			Role(roles[i%len(roles)], lineages[i%len(lineages)], mutings[i%len(mutings)]).
			Place(vis, placement).
			Build())
		if any(f) != nil {
			tb.Fatalf("agent %d Build failed: %v", i, f)
		}
		agents = append(agents, a)
	}
	cards := make([]fleetcount.Card, 0, 24)
	for i := range 24 {
		asker := opt.None[agentref.Ref]()
		if i%4 != 0 {
			asker = opt.Some(benchFCRef(tb, "s"+string(rune('a'+(i%26)))+"0"))
		}
		id, f := outcome.Unpack(agentref.ParseInteractionID("ix-bench-" + string(rune('a'+i%26)) + "-" + string(rune('0'+i/26))))
		if any(f) != nil {
			tb.Fatalf("ParseInteractionID failed: %v", f)
		}
		c, cf := outcome.Unpack(fleetcount.NewCardBuilder(id, fleetcounttest.Slot(i)).
			Asker(asker).
			Standing(standings[i%len(standings)], holdings[i%len(holdings)], tellings[i%len(tellings)], benchFCMinute(tb, i%20)).
			Build())
		if any(cf) != nil {
			tb.Fatalf("card %d Build failed: %v", i, cf)
		}
		cards = append(cards, c)
	}
	return agents, cards
}

type benchFCTally struct {
	rows     int
	sawTotal bool
}

func (v *benchFCTally) VisitAgent(slot.Slot, fleetcount.Why, instant.Instant) { v.rows++ }
func (v *benchFCTally) VisitCard(slot.Slot, fleetcount.Why)                   { v.rows++ }
func (v *benchFCTally) VisitAgentByCard(slot.Slot, slot.Slot, fleetcount.Why) { v.rows++ }
func (v *benchFCTally) VisitCardUnder(slot.Slot)                              { v.rows++ }
func (v *benchFCTally) VisitTotal(fleetcount.RowCount)                        { v.sawTotal = true }

func benchFCSurface(b *testing.B, on fleetcount.Surface) {
	b.Helper()
	agents, cards := benchFCFleet(b)
	as := fleetcount.NewAgents(agents)
	cs := fleetcount.NewCards(cards)
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		tally := fleetcount.AgentsNeedsYou(on, as, cs)
		var v benchFCTally
		tally.Accept(&v)
		if !v.sawTotal {
			b.Fatal("tally did not tell its total")
		}
		sink += v.rows
	}
	if sink == 0 {
		b.Fatal("tally produced no rows")
	}
}

// BenchmarkRapidFleetCountBadge measures the Agents list tally over a 32-agent, 24-card fleet.
func BenchmarkRapidFleetCountBadge(b *testing.B) {
	benchFCSurface(b, fleetcount.SurfaceBadge())
}

// BenchmarkRapidFleetCountLiveActivity measures the Live Activity tally over the same fleet.
func BenchmarkRapidFleetCountLiveActivity(b *testing.B) {
	benchFCSurface(b, fleetcount.SurfaceLiveActivity())
}

// BenchmarkRapidFleetCountPersonaCards measures the Persona cards tally over the same fleet.
func BenchmarkRapidFleetCountPersonaCards(b *testing.B) {
	benchFCSurface(b, fleetcount.SurfacePersonaCards())
}
