package fleetcount_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcounttest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/domainkit/slot"
	"pgregory.net/rapid"
)

func rapidFCMinute(m int) instant.Instant {
	return instant.At(time.Date(2026, 11, 22, 9, m, 0, 0, time.UTC))
}

func rapidFCRef(rt *rapid.T, session string) agentref.Ref {
	rt.Helper()
	v, f := outcome.Unpack(agentref.ParseRef("mac", session))
	if any(f) != nil {
		rt.Fatalf("ParseRef(%q) failed: %v", session, f)
	}
	return v
}

func rapidFCInteractionID(rt *rapid.T, raw string) agentref.InteractionID {
	rt.Helper()
	v, f := outcome.Unpack(agentref.ParseInteractionID(raw))
	if any(f) != nil {
		rt.Fatalf("ParseInteractionID(%q) failed: %v", raw, f)
	}
	return v
}

type rapidFCRow struct {
	kind      string
	agentSlot slot.Slot
	hasAgent  bool
	cardSlot  slot.Slot
	hasCard   bool
	why       fleetcount.Why
	since     instant.Instant
}

type rapidFCTally struct {
	rows     []rapidFCRow
	total    fleetcount.RowCount
	sawTotal bool
}

func (v *rapidFCTally) VisitAgent(agent slot.Slot, why fleetcount.Why, since instant.Instant) {
	v.rows = append(v.rows, rapidFCRow{kind: "agent", agentSlot: agent, hasAgent: true, why: why, since: since})
}

func (v *rapidFCTally) VisitCard(card slot.Slot, why fleetcount.Why) {
	v.rows = append(v.rows, rapidFCRow{kind: "card", cardSlot: card, hasCard: true, why: why})
}

func (v *rapidFCTally) VisitAgentByCard(agent, card slot.Slot, why fleetcount.Why) {
	v.rows = append(v.rows, rapidFCRow{kind: "agentByCard", agentSlot: agent, hasAgent: true, cardSlot: card, hasCard: true, why: why})
}

func (v *rapidFCTally) VisitCardUnder(card slot.Slot) {
	v.rows = append(v.rows, rapidFCRow{kind: "cardUnder", cardSlot: card, hasCard: true})
}

func (v *rapidFCTally) VisitTotal(total fleetcount.RowCount) {
	v.total = total
	v.sawTotal = true
}

func rapidFCTallyOf(on fleetcount.Surface, agents []fleetcount.Agent, cards []fleetcount.Card) (rapidFCTally, fleetcount.Tally) {
	tally := fleetcount.AgentsNeedsYou(on, fleetcount.NewAgents(agents), fleetcount.NewCards(cards))
	var v rapidFCTally
	tally.Accept(&v)
	return v, tally
}

type rapidFCAgentMeta struct {
	session    string
	visibility fleetcount.Visibility
	muting     fleetcount.Muting
	role       fleetcount.Role
	lineage    fleetcount.Lineage
	state      fleetcount.State
}

type rapidFCCardMeta struct {
	asker    string // empty for no asker
	standing fleetcount.CardStanding
	holding  fleetcount.Holding
	telling  fleetcount.Telling
}

func rapidFCDrawAgents(rt *rapid.T, n int) ([]fleetcount.Agent, []rapidFCAgentMeta) {
	agents := make([]fleetcount.Agent, 0, n)
	metas := make([]rapidFCAgentMeta, 0, n)
	states := []fleetcount.State{fleetcount.StateWorking(), fleetcount.StateNeedsYou(), fleetcount.StateFinished(), fleetcount.StateIdle()}
	roles := []fleetcount.Role{fleetcount.RoleWorker(), fleetcount.RoleAssistant()}
	lineages := []fleetcount.Lineage{fleetcount.LineageRoot(), fleetcount.LineageSubtask()}
	mutings := []fleetcount.Muting{fleetcount.MutingHeard(), fleetcount.MutingMuted()}
	visibilities := []fleetcount.Visibility{fleetcount.VisibilityListed(), fleetcount.VisibilityQuiet(), fleetcount.VisibilityHiddenByDirectory()}
	for i := range n {
		session := fmt.Sprintf("s%d", i)
		state := states[rapid.IntRange(0, len(states)-1).Draw(rt, fmt.Sprintf("state%d", i))]
		role := roles[rapid.IntRange(0, len(roles)-1).Draw(rt, fmt.Sprintf("role%d", i))]
		lineage := lineages[rapid.IntRange(0, len(lineages)-1).Draw(rt, fmt.Sprintf("lineage%d", i))]
		muting := mutings[rapid.IntRange(0, len(mutings)-1).Draw(rt, fmt.Sprintf("muting%d", i))]
		visibility := visibilities[rapid.IntRange(0, len(visibilities)-1).Draw(rt, fmt.Sprintf("visibility%d", i))]
		since := opt.Some(rapidFCMinute(rapid.IntRange(0, 20).Draw(rt, fmt.Sprintf("since%d", i))))
		if rapid.Bool().Draw(rt, fmt.Sprintf("unknownSince%d", i)) {
			since = opt.None[instant.Instant]()
		}
		var updated instant.Instant
		if rapid.Bool().Draw(rt, fmt.Sprintf("knownUpdated%d", i)) {
			updated = rapidFCMinute(rapid.IntRange(0, 20).Draw(rt, fmt.Sprintf("updated%d", i)))
		}
		placement := fleetcount.PlacementOwnRow()
		if i > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("under%d", i)) {
			placement = fleetcount.PlacementUnder(rapidFCRef(rt, fmt.Sprintf("s%d", rapid.IntRange(0, i-1).Draw(rt, fmt.Sprintf("underPick%d", i)))))
		} else if i == 0 && rapid.Bool().Draw(rt, fmt.Sprintf("underGhost%d", i)) {
			placement = fleetcount.PlacementUnder(rapidFCRef(rt, "ghost"))
		}
		val, fail := outcome.Unpack(fleetcount.NewAgentBuilder(rapidFCRef(rt, session), fleetcounttest.Slot(i)).
			State(state, since, updated).
			Role(role, lineage, muting).
			Place(visibility, placement).
			Build())
		if any(fail) != nil {
			rt.Fatalf("agent %d Build failed: %v", i, fail)
		}
		agents = append(agents, val)
		metas = append(metas, rapidFCAgentMeta{session: session, visibility: visibility, muting: muting, role: role, lineage: lineage, state: state})
	}
	return agents, metas
}

func rapidFCDrawCards(rt *rapid.T, n int, sessions []string, extra string) ([]fleetcount.Card, []rapidFCCardMeta) {
	cards := make([]fleetcount.Card, 0, n)
	metas := make([]rapidFCCardMeta, 0, n)
	standings := []fleetcount.CardStanding{fleetcount.CardStandingStands(), fleetcount.CardStandingForm(), fleetcount.CardStandingDisplayCopy()}
	holdings := []fleetcount.Holding{fleetcount.HoldingForTheOwner(), fleetcount.HoldingHeldByPersona(), fleetcount.HoldingHeldBySupervisor()}
	tellings := []fleetcount.Telling{fleetcount.TellingTold(), fleetcount.TellingUntold()}
	askerPool := append([]string{""}, sessions...)
	if extra != "" {
		askerPool = append(askerPool, extra)
	}
	for i := range n {
		asker := askerPool[rapid.IntRange(0, len(askerPool)-1).Draw(rt, fmt.Sprintf("asker%d", i))]
		standing := standings[rapid.IntRange(0, len(standings)-1).Draw(rt, fmt.Sprintf("standing%d", i))]
		holding := holdings[rapid.IntRange(0, len(holdings)-1).Draw(rt, fmt.Sprintf("holding%d", i))]
		telling := tellings[rapid.IntRange(0, len(tellings)-1).Draw(rt, fmt.Sprintf("telling%d", i))]
		optAsker := opt.None[agentref.Ref]()
		if asker != "" {
			optAsker = opt.Some(rapidFCRef(rt, asker))
		}
		val, fail := outcome.Unpack(fleetcount.NewCardBuilder(rapidFCInteractionID(rt, fmt.Sprintf("ix-rapid-%d", i)), fleetcounttest.Slot(i)).
			Asker(optAsker).
			Standing(standing, holding, telling, rapidFCMinute(rapid.IntRange(0, 20).Draw(rt, fmt.Sprintf("asked%d", i)))).
			Build())
		if any(fail) != nil {
			rt.Fatalf("card %d Build failed: %v", i, fail)
		}
		cards = append(cards, val)
		metas = append(metas, rapidFCCardMeta{asker: asker, standing: standing, holding: holding, telling: telling})
	}
	return cards, metas
}

// TestRapidFleetCountSurfaceInvariants drives all four surfaces with generated fleets and cards,
// asserting counts, row eligibility, surface isolation, ordering structure, hidden/quiet/muted
// exclusion and the display-copy and determinism invariants.
func TestRapidFleetCountSurfaceInvariants(t *testing.T) {
	surfaces := []fleetcount.Surface{fleetcount.SurfaceBadge(), fleetcount.SurfaceLiveActivity(), fleetcount.SurfaceLink(), fleetcount.SurfacePersonaCards()}
	rapid.Check(t, func(rt *rapid.T) {
		nAgents := rapid.IntRange(0, 6).Draw(rt, "nAgents")
		nCards := rapid.IntRange(0, 7).Draw(rt, "nCards")
		agents, agentMeta := rapidFCDrawAgents(rt, nAgents)
		sessions := make([]string, 0, nAgents)
		for i := range nAgents {
			sessions = append(sessions, fmt.Sprintf("s%d", i))
		}
		cards, cardMeta := rapidFCDrawCards(rt, nCards, sessions, "ghost")

		agentSlots := make([]slot.Slot, nAgents)
		for i := range nAgents {
			agentSlots[i] = fleetcounttest.Slot(i)
		}
		cardSlots := make([]slot.Slot, nCards)
		for i := range nCards {
			cardSlots[i] = fleetcounttest.Slot(i)
		}
		for _, on := range surfaces {
			view, tally := rapidFCTallyOf(on, agents, cards)
			if !view.sawTotal {
				rt.Fatalf("surface tally did not tell its total")
			}
			if !tally.On(on) {
				rt.Fatal("tally is not on the surface it was decided for")
			}
			for _, other := range surfaces {
				if other != on && tally.On(other) {
					rt.Fatal("tally reports being on another surface")
				}
			}

			// Determinism: the same inputs produce the same rows and count.
			view2, _ := rapidFCTallyOf(on, agents, cards)
			if !slices.Equal(view.rows, view2.rows) || view.total != view2.total {
				rt.Fatal("tally is not deterministic for the same inputs")
			}

			// Per-surface row shapes and totals.
			needYouRows := 0
			primaryAgents := map[int]bool{}
			primaryCards := map[int]bool{}
			for i, r := range view.rows {
				agentIdx, cardIdx := -1, -1
				if r.hasAgent {
					agentIdx = slices.Index(agentSlots, r.agentSlot)
					if agentIdx < 0 {
						rt.Fatalf("row %d references unknown agent slot: %+v", i, r)
					}
				}
				if r.hasCard {
					cardIdx = slices.Index(cardSlots, r.cardSlot)
					if cardIdx < 0 {
						rt.Fatalf("row %d references unknown card slot: %+v", i, r)
					}
				}
				if r.kind != "cardUnder" && r.why == fleetcount.WhyNeedsYou() {
					needYouRows++
				}
				switch on {
				case fleetcount.SurfaceBadge():
					switch r.kind {
					case "agent", "card", "agentByCard", "cardUnder":
					default:
						rt.Fatalf("badge row has unknown kind %q", r.kind)
					}
					if agentIdx >= 0 {
						if primaryAgents[agentIdx] {
							rt.Fatalf("badge lists agent slot %d twice", agentIdx)
						}
						primaryAgents[agentIdx] = true
					}
					if cardIdx >= 0 && r.kind != "cardUnder" {
						if primaryCards[cardIdx] {
							rt.Fatalf("badge lists card slot %d twice", cardIdx)
						}
						primaryCards[cardIdx] = true
					}
					if r.kind == "cardUnder" {
						if i == 0 || view.rows[i-1].kind != "agentByCard" && view.rows[i-1].kind != "cardUnder" {
							rt.Fatalf("cardUnder row %d does not follow an agent row: %+v", i, view.rows)
						}
					}
				case fleetcount.SurfaceLiveActivity(), fleetcount.SurfaceLink():
					if r.kind != "agent" && r.kind != "agentByCard" {
						rt.Fatalf("%v row has unexpected kind %q", on, r.kind)
					}
					if primaryAgents[agentIdx] {
						rt.Fatalf("%v lists agent slot %d twice", on, agentIdx)
					}
					primaryAgents[agentIdx] = true
				case fleetcount.SurfacePersonaCards():
					if r.kind != "card" {
						rt.Fatalf("persona cards row has unexpected kind %q", r.kind)
					}
					if primaryCards[cardIdx] {
						rt.Fatalf("persona cards lists card slot %d twice", cardIdx)
					}
					primaryCards[cardIdx] = true
				}
				if agentIdx >= 0 {
					meta := agentMeta[agentIdx]
					if meta.visibility == fleetcount.VisibilityHiddenByDirectory() {
						rt.Fatalf("%v lists directory-hidden agent slot %d", on, agentIdx)
					}
					if on == fleetcount.SurfaceLiveActivity() || on == fleetcount.SurfaceLink() {
						if meta.visibility != fleetcount.VisibilityListed() || !agents[agentIdx].Counts(on) {
							rt.Fatalf("%v lists agent slot %d that does not count (visibility=%v)", on, agentIdx, meta.visibility)
						}
					}
					if on == fleetcount.SurfaceBadge() {
						if r.why == fleetcount.WhyMuted() && meta.muting != fleetcount.MutingMuted() {
							rt.Fatalf("badge muted row for heard agent slot %d", agentIdx)
						}
						if r.why == fleetcount.WhyQuiet() && meta.visibility != fleetcount.VisibilityQuiet() {
							rt.Fatalf("badge quiet row for listed agent slot %d", agentIdx)
						}
						if r.why == fleetcount.WhyNeedsYou() && !agents[agentIdx].Counts(on) {
							rt.Fatalf("badge counted row for agent slot %d that does not count", agentIdx)
						}
					}
				}
				if cardIdx >= 0 {
					cm := cardMeta[cardIdx]
					if cm.standing == fleetcount.CardStandingDisplayCopy() {
						rt.Fatalf("%v lists display-copy card slot %d", on, cardIdx)
					}
					switch on {
					case fleetcount.SurfaceBadge():
						if r.kind == "card" && (cm.asker != "" || cm.holding == fleetcount.HoldingHeldBySupervisor()) {
							rt.Fatalf("badge standalone card row for asker=%q holding=%v", cm.asker, cm.holding)
						}
					case fleetcount.SurfacePersonaCards():
						if cm.holding != fleetcount.HoldingForTheOwner() {
							rt.Fatalf("persona cards lists non-owner holding card slot %d", cardIdx)
						}
						if cm.asker != "" {
							eligible := false
							for j, meta := range agentMeta {
								if meta.session == cm.asker && agents[j].Counts(on) {
									eligible = true
									break
								}
							}
							if !eligible {
								rt.Fatalf("persona cards lists card %d for ineligible asker %q", cardIdx, cm.asker)
							}
						}
					case fleetcount.SurfaceLiveActivity(), fleetcount.SurfaceLink():
						if cm.standing != fleetcount.CardStandingStands() {
							// Only agentByCard rows carry a card; it must stand.
							if r.kind == "agentByCard" {
								rt.Fatalf("%v agentByCard uses non-standing card slot %d", on, cardIdx)
							}
						}
					}
				}
			}
			if on == fleetcount.SurfaceBadge() {
				if want := fleetcount.ParseRowCount(needYouRows); view.total != want {
					rt.Fatalf("badge total differs from counted needs_you rows %d", needYouRows)
				}
			} else if want := fleetcount.ParseRowCount(len(view.rows)); view.total != want {
				rt.Fatalf("%v total differs from row count %d", on, len(view.rows))
			}
		}

		// Metamorphic: a display-copy card changes no surface.
		displayCard, fail := outcome.Unpack(fleetcount.NewCardBuilder(rapidFCInteractionID(rt, "ix-rapid-display"), fleetcounttest.Slot(nCards)).
			Asker(opt.Some(rapidFCRef(rt, "s0"))).
			Standing(fleetcount.CardStandingDisplayCopy(), fleetcount.HoldingForTheOwner(), fleetcount.TellingTold(), rapidFCMinute(3)).
			Build())
		if any(fail) != nil {
			rt.Fatalf("display card Build failed: %v", fail)
		}
		withDisplay := append(slices.Clone(cards), displayCard)
		for _, on := range surfaces {
			before, _ := rapidFCTallyOf(on, agents, cards)
			after, _ := rapidFCTallyOf(on, agents, withDisplay)
			if len(before.rows) != len(after.rows) || before.total != after.total {
				rt.Fatalf("%v: adding a display-copy card changed the tally", on)
			}
			for i := range before.rows {
				if before.rows[i] != after.rows[i] {
					rt.Fatalf("%v: adding a display-copy card changed row %d: %+v vs %+v", on, i, before.rows[i], after.rows[i])
				}
			}
		}

		// Zero Tally is on no surface.
		var zero fleetcount.Tally
		for _, on := range surfaces {
			if zero.On(on) {
				rt.Fatal("zero Tally reports being on a surface")
			}
		}
	})
}
