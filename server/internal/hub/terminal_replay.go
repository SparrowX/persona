package hub

import "github.com/nwverse/persona/server/internal/hub/extterminal"

const (
	terminalReplayCaughtUp = extterminal.ReplayCaughtUp
	terminalReplayRebuild  = extterminal.ReplayRebuild
	terminalReplayGone     = extterminal.ReplayGone
)

type terminalReplayReply = extterminal.ReplayReply

// terminalReplay snapshots the kept frames in the lock that orders live output.
func (h *Hub) terminalReplay(c *client, asked, session, requestID, epoch string, after int) {
	if len(requestID) > 128 {
		return
	}
	reply := terminalReplayReply{Type: "terminal_replay", MachineID: asked, SessionID: session,
		RequestID: requestID, Status: terminalReplayGone, Frames: []termFrame{}}
	if !terminalLocalOutputEnabled() || !h.terminalSocketActive(c) {
		c.sendTerm(reply)
		return
	}
	m := h.localMachine(asked)
	if m == nil {
		c.sendTerm(reply)
		return
	}
	t := &h.terms
	t.mu.Lock()
	var yield terminalYield
	defer func() {
		t.mu.Unlock()
		h.finishTerminalYield(yield)
	}()
	r := t.relays[[2]string{m.cfg.ID, session}]
	if r != nil && !r.fitted {
		if _, subscribed := r.subs[c][asked]; subscribed {
			reply.Fill(r.epoch, r.frames, epoch, after)
		}
	}
	if len(reply.Frames) > 0 {
		yield = h.sendTerminalLocked(c, [2]string{m.cfg.ID, session}, asked, reply)
	} else {
		c.sendTerm(reply)
	}
}
