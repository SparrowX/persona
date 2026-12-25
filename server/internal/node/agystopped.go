package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy conversation the user closed or stopped is listed as stopped (#14520).
// The stop-mark eviction, grace-window, and projection rules live in
// node/agentexec/agy (stopped.go); this file synchronizes n.agyStopped under n.mu.

// agyStop aliases the user-stop mark owned by node/agentexec/agy.
type agyStop = agy.StopMark

// noteAgyStopped: the user is closing or stopping session id's Agent (saveStopCause). When id is a live agy pane's row
// whose conversation is known, that conversation is listed as stopped from now on (markAgyStopped).
func (n *Node) noteAgyStopped(id string) {
	a, ok := n.agent(id)
	if !ok || a.Agent != agyAgent || a.PaneID == "" || id != otherSession(a) {
		return
	}
	conversation := n.agyConversation(id, a.PaneID)
	if conversation == "" {
		return
	}
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	agy.NoteStopMark(&n.agyStopped, conversation, id, now)
}

// clearAgyStopped forgets a user-stop mark on conversation id once a companion send or compact continues it, so a
// resumed turn inside StopGrace is neither masked as StatusOffline (StopUser) nor trapped offline if it finishes
// within that minute. Marks recorded after at are kept so a concurrent user close during an in-flight call wins.
func (n *Node) clearAgyStopped(id string, at time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return agy.ClearStopMark(n.agyStopped, id, at)
}

// markAgyStopped lists the conversations the user stopped (noteAgyStopped) as stopped on list's rows under their own
// ids, and forgets the ones that run again. live is the own id (agy-<conversation>) of the conversation each live agy
// pane's row shows in this pass, by row (sessionListIn).
func (n *Node) markAgyStopped(list []proto.Session, live map[string]string) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	agy.ApplyStopMarks(n.agyStopped, list, live, now)
}
