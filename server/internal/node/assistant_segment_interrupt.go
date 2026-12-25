package node

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/rpc"
)

// segmentTurnRefusal is why a segment's turn cannot be interrupted now, a closed set with one constructor per value
// (docs/server/architecture.md "Closed sets and lifecycles"). It is comparable. The zero segmentTurnRefusal is
// segmentNoRefusal. Its code is the reason on the wire and the refusal's RPC error code.
type segmentTurnRefusal struct{ code string }

// segmentBusy is a conversation busy with something else (typing, compaction, a held write).
func segmentBusy() segmentTurnRefusal {
	return segmentTurnRefusal{code: nodeassistant.W122InterruptCodeBusy}
}

// segmentInterruptUnknown is an interrupt sent whose outcome the node could not confirm.
func segmentInterruptUnknown() segmentTurnRefusal {
	return segmentTurnRefusal{code: nodeassistant.W122InterruptCodeUnknown}
}

// refused reports whether r refuses the interrupt (any value but segmentNoRefusal).
func (r segmentTurnRefusal) refused() bool { return r.code != "" }

// MarshalJSON writes the reason as the wire's string.
func (r segmentTurnRefusal) MarshalJSON() ([]byte, error) { return json.Marshal(r.code) }

type segmentTurnState struct {
	Status    string             `json:"status"`
	TurnID    string             `json:"turn_id,omitempty"`
	ExpiresAt *time.Time         `json:"expires_at,omitempty"`
	Reason    segmentTurnRefusal `json:"reason,omitzero"`
}

func (n *Node) segmentHasInteraction(id string) bool {
	return n.hasPendingInteraction(id) || n.activeAskTable().Active(id)
}

func w122RootTurnState(st nodeassistant.W122InterruptTurnState) segmentTurnState {
	return segmentTurnState{
		Status:    st.Status(),
		TurnID:    st.TurnID(),
		ExpiresAt: st.ExpiresAt(),
		Reason:    segmentTurnRefusal{code: st.Reason().Code()},
	}
}

func (n *Node) segmentTurn(id string) (*codexConn, segmentTurnState) {
	conn, state := nodeassistant.W122SegmentTurn(w122InterruptDeps{w122SegmentDeps{n}}, id)
	var c *codexConn
	if conn != nil {
		c, _ = conn.Raw().(*codexConn)
	}
	return c, w122RootTurnState(state)
}

func (state segmentTurnState) refusal(ctx context.Context, code segmentTurnRefusal) error {
	state.Reason = code
	delivered := deliveredNone
	if code == segmentInterruptUnknown() {
		delivered = deliveredUnknown
	}
	data, _ := json.Marshal(struct {
		segmentTurnState
		Delivered string `json:"delivered"`
	}{state, delivered})
	key := code.code
	if code == segmentBusy() {
		key = "busy"
	}
	return &rpc.Error{Code: code.code, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+key), Data: data}
}

// Segment interruption is independent of session.interrupt. It cannot stop a process, cancel a scheduled follow-up,
// or clean a thread's terminals. Only a locally owned Codex thread currently exposes a native turn identity here.
func (n *Node) assistantSegmentTurn(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	value, err := nodeassistant.W122SegmentInterrupt(w122InterruptDeps{w122SegmentDeps{n}}, ctx, method, raw)
	if err != nil {
		return nil, err
	}
	if state, ok := value.(nodeassistant.W122InterruptTurnState); ok {
		return w122RootTurnState(state), nil
	}
	return value, nil
}

// w122InterruptDeps adapts node process/runtime lookup and the root rpc refusal
// encoding to the assistant subpackage interrupt ports.
type w122InterruptDeps struct{ w122SegmentDeps }

func (d w122InterruptDeps) W122InterruptProcess(id string) (nodeassistant.W122InterruptProc, bool) {
	d.n.mu.Lock()
	p := d.n.processes.Session(id)
	recovering := d.n.recoveryReg().Lookup(id) != nil
	d.n.mu.Unlock()
	if p == nil {
		return nil, recovering
	}
	return w122InterruptProc{n: d.n, p: p}, recovering
}
func (d w122InterruptDeps) W122InterruptRuntimeSessionID(id string) bool { return runtimeSessionID(id) }
func (d w122InterruptDeps) W122InterruptAgyOpenHeld(id string) bool {
	_, _, held := d.n.agyOpenIn(id)
	return held
}
func (d w122InterruptDeps) W122InterruptRefusalError(ctx context.Context, state nodeassistant.W122InterruptTurnState, code nodeassistant.W122InterruptRefusal) error {
	return w122RootTurnState(state).refusal(ctx, segmentTurnRefusal{code: code.Code()})
}

type w122InterruptProc struct {
	n *Node
	p *assistantProc
}

func (w w122InterruptProc) Lock()               { w.p.mu.Lock() }
func (w w122InterruptProc) Unlock()             { w.p.mu.Unlock() }
func (w w122InterruptProc) ID() string          { return w.p.id }
func (w w122InterruptProc) Attributable() bool  { return w.p.attributable() }
func (w w122InterruptProc) WorkingLocked() bool { return w.p.workingLocked() }
func (w w122InterruptProc) Agent() string       { return w.p.agent }
func (w w122InterruptProc) Compacting() bool    { return w.p.compacting }
func (w w122InterruptProc) Manual() bool        { return w.p.manual }
func (w w122InterruptProc) Busy() bool          { return w.p.busy }
func (w w122InterruptProc) WrittenHeld() bool {
	return slices.ContainsFunc(w.p.written, w.p.holdsLocked)
}
func (w w122InterruptProc) Codex() nodeassistant.W122InterruptCodex {
	if w.p.cx == nil {
		return nil
	}
	return w122InterruptCodex{n: w.n, c: w.p.cx}
}

type w122InterruptCodex struct {
	n *Node
	c *codexConn
}

func (h w122InterruptCodex) Raw() any               { return h.c }
func (h w122InterruptCodex) Lock()                  { h.c.mu.Lock() }
func (h w122InterruptCodex) Unlock()                { h.c.mu.Unlock() }
func (h w122InterruptCodex) ThreadIDLocked() string { return h.c.threadID }
func (h w122InterruptCodex) ClosedLocked() bool     { return h.c.closed }
func (h w122InterruptCodex) TurnIDLocked() string   { return h.c.turnID }
func (h w122InterruptCodex) AsksLocked() int        { return len(h.c.asks) }
func (h w122InterruptCodex) ThreadID() string {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	return h.c.threadID
}
func (h w122InterruptCodex) ProcLive() error { return h.n.checkLiveAssistantDir(h.c.p) }
func (h w122InterruptCodex) BackgroundTaskCount(ctx context.Context) (int, error) {
	tasks, err := h.c.readBackgroundTasks(ctx)
	return len(tasks), err
}
func (h w122InterruptCodex) ReadThread(ctx context.Context, threadID string) (nodeassistant.W122InterruptThreadRead, error) {
	var native struct {
		Thread struct {
			ID     string
			Status remoteThreadStatus
		}
	}
	err := h.c.call(ctx, "thread/read", struct {
		IncludeTurns bool   `json:"includeTurns"`
		ThreadID     string `json:"threadId"`
	}{IncludeTurns: false, ThreadID: threadID}, &native)
	return nodeassistant.NewW122InterruptThreadRead(native.Thread.ID, native.Thread.Status.Type,
		native.Thread.Status.sessionStatus()), err
}
func (h w122InterruptCodex) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	return h.c.call(ctx, "turn/interrupt", struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
	}{ThreadID: threadID, TurnID: turnID}, nil)
}
