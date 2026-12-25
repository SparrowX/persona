package node

import "github.com/nwverse/persona/server/internal/node/agentexec/agy"

// agyCompactionCursor aliases the pure checkpoint-matching cursor owned by node/agentexec/agy.
type agyCompactionCursor = agy.CompactionCursor

func localAgyCompactionRuntime(h *runtimeConn) bool {
	return h != nil && h.agent() == agyAgent && !h.isDaemon() && !h.remoteAgent()
}

func (n *Node) refreshAgyCompactions(id string, assistant bool, pass *codexListPass) {
	if n.state == nil {
		return
	}
	st, ok := n.state.get(id)
	if !ok || !agy.CompactionSessionEligible(st.RemoteAgent, assistant, st.RuntimeAssistant, st.TaskExecution, st.IsMain) {
		return
	}
	if !localAgyCompactionRuntime(n.runtimes.ownerOf(id)) {
		return
	}
	// A list can be built while session.send is still acknowledging an input or /compact.
	// The send checks again under this lock, so a late list cannot undo its context bookkeeping.
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	n.observeAgyCompactionsLockedIn(id, false, pass)
}

// observeAgyCompactionsLocked runs with the session's typing lock. The first readable transcript is a
// baseline after restart. A conversation just created by this node can start with an empty baseline.
func (n *Node) observeAgyCompactionsLocked(id string, startedNew bool) *agyCompactionCursor {
	return n.observeAgyCompactionsLockedIn(id, startedNew, nil)
}

func (n *Node) observeAgyCompactionsLockedIn(id string, startedNew bool, pass *codexListPass) *agyCompactionCursor {
	conversation, ok := agy.CompactionConversationID(id, validID)
	if !ok {
		return nil
	}
	u, readable := n.agyTranscriptMeta(conversation)
	// Compaction bookkeeping needs an observation made under the typing lock. Later list readers can share it.
	pass.rememberAgyMeta(conversation, u, readable)
	n.mu.Lock()
	cursor := n.agyCompactions[id]
	known := cursor != nil
	if !known && (readable || startedNew) {
		cursor = agy.NewCompactionCursor(len(u.Checkpoints()))
		if n.agyCompactions == nil {
			n.agyCompactions = make(map[string]*agyCompactionCursor)
		}
		n.agyCompactions[id] = cursor
	}
	n.mu.Unlock()
	if !readable {
		return cursor
	}
	if cursor.Observe(u.Checkpoints(), u.LastInput(), known) {
		n.contextCompacted(id)
	}
	return cursor
}

func (n *Node) explicitRuntimeContextCompacted(id string, cursor *agyCompactionCursor) {
	cursor.MarkExplicitPending()
	n.contextCompacted(id)
}
