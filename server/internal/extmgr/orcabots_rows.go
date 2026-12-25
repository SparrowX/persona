package extmgr

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The rows of Agents → Bots (#41188). The manager keeps what each bot's row says as its computer's roster last had it,
// for the bots it found and those an endpoint in manager.json registers by hand, and their sources answer with that alone
// (heldOrcaBot). So a list asks no computer, and the apps hear of a row when it changes and only then. A computer is read
// every orcaBotsEvery, and at once when it connects or its node says its bots changed.

// orcaBotRef is one bot on one computer.
type orcaBotRef struct {
	machine string
	bot     proto.OrcaRef
}

// orcaBotHeld is a bot as last read and what its row says of it. away: at the last look its computer was offline, its
// Orca did not run, or Orca no longer had it.
type orcaBotHeld struct {
	bot  proto.OrcaBot
	away bool
	row  agents.BotRow
}

// boundOrcaBots are the bots endpoints in manager.json register by hand, by their source's name.
func (h *Manager) boundOrcaBots() map[string]orcaBotRef {
	bound := map[string]orcaBotRef{}
	for _, e := range h.cfg.Bots.Endpoints {
		if e.BotID != "" {
			bound["bot_"+e.ID] = orcaBotRef{e.MachineID, proto.OrcaRef(e.BotID)}
		}
	}
	return bound
}

// readsOrcaBots: m's bots are read: it is there, its node can say them, and somebody wants them (with discovery off, only
// an endpoint registered by hand does).
func (h *Manager) readsOrcaBots(m *Machine) bool {
	if h.agents == nil || !m.isOnline() || !m.orcaBotsCapable() {
		return false
	}
	if h.orcaBotsOn() {
		return true
	}
	for _, ref := range h.boundOrcaBots() {
		if ref.machine == m.cfg.ID {
			return true
		}
	}
	return false
}

// orcaBotsChanged reads machine's bots now, off the caller's goroutine: its node said they changed, or it has just
// connected.
func (h *Manager) orcaBotsChanged(machine string) {
	m := h.machineByID(machine)
	if m == nil || !h.readsOrcaBots(m) {
		return
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background() // a manager that does not run (tests)
	}
	go func() {
		defer h.containPanic()
		h.readOrcaBots(ctx, m)
	}()
}

// readOrcaBots reads m's bots and brings their sources and rows in step; one that does not answer keeps its bots as they
// were. A computer is read once at a time: what is told of it meanwhile may be newer than that read, so it is read once
// more then.
func (h *Manager) readOrcaBots(ctx context.Context, m *Machine) {
	d, id := &h.orcaBots, m.cfg.ID
	for ok := d.beginRead(id); ok; ok = d.readAgain(id, ctx.Err() == nil) {
		if roster, err := h.orcaRoster(ctx, m); err == nil {
			h.keepOrcaBots(id, roster)
		}
	}
}

// beginRead takes machine's read; false while one is under way, which then reads once more.
func (d *orcaBotDiscovery) beginRead(machine string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, busy := d.reading[machine]; busy {
		d.reading[machine] = true
		return false
	}
	if d.reading == nil {
		d.reading = map[string]bool{}
	}
	d.reading[machine] = false
	return true
}

// readAgain ends machine's read; true when another was asked for meanwhile (and the manager still runs): it goes on.
func (d *orcaBotDiscovery) readAgain(machine string, running bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reading[machine] && running {
		d.reading[machine] = false
		return true
	}
	delete(d.reading, machine)
	return false
}

// holdOrcaBots keeps bots as machine's last read and tells the apps of those whose rows changed; only bots that have a
// source are kept. complete: they are all that can be reached there now, so any other kept of it is away.
func (h *Manager) holdOrcaBots(machine string, bots []proto.OrcaBot, complete bool) {
	machineName := ""
	if m := h.localMachine(machine); m != nil {
		machineName = m.name()
	}
	d := &h.orcaBots
	d.mu.Lock()
	sources := map[orcaBotRef][]string{} // machine's bots that have one, by hand or found
	for name, ref := range h.boundOrcaBots() {
		if ref.machine == machine {
			sources[ref] = append(sources[ref], name)
		}
	}
	for name, reg := range d.found {
		if reg.MachineID == machine {
			ref := orcaBotRef{machine, proto.OrcaRef(reg.BotID)}
			sources[ref] = append(sources[ref], name)
		}
	}
	if d.held == nil {
		d.held = map[orcaBotRef]orcaBotHeld{}
	}
	var changed []string
	for ref, names := range sources {
		old, known := d.held[ref]
		now := old
		if i := slices.IndexFunc(bots, func(b proto.OrcaBot) bool { return b.BotID == ref.bot }); i >= 0 {
			now = orcaBotHeld{bot: bots[i]}
		} else if !known {
			continue // registered by hand and never read: its source asks the computer, as before
		} else if complete {
			now.away = true
		}
		now.row = agents.RowOfBot(wireids.MachineID(machine), machineName, now.bot, !now.away)
		if d.held[ref] = now; !known || now.row != old.row {
			changed = append(changed, names...) // one found just now has no source yet: adding it tells the apps
		}
	}
	maps.DeleteFunc(d.held, func(ref orcaBotRef, _ orcaBotHeld) bool { return ref.machine == machine && sources[ref] == nil })
	d.mu.Unlock()
	slices.Sort(changed)
	for _, name := range changed {
		h.agents.Updated(name, []string{agents.BotSessionKey})
	}
}

// heldOrcaBot is the row of a bot as last read (agents.BotLookup).
func (h *Manager) heldOrcaBot(machineID, botID string) (row agents.BotRow, ok bool) {
	d := &h.orcaBots
	d.mu.Lock()
	defer d.mu.Unlock()
	held, ok := d.held[orcaBotRef{machineID, proto.OrcaRef(botID)}]
	return held.row, ok
}
