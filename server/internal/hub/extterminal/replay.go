package extterminal

// Replay status values on the terminal_replay wire response.
const (
	ReplayCaughtUp = "caught_up"
	ReplayRebuild  = "full_rebuild"
	ReplayGone     = "watch_gone"
)

// ReplayReply names the unexported wire shape for hub callers.
type ReplayReply = replayReply

type replayReply struct {
	Type      string  `json:"type"`
	MachineID string  `json:"machine_id"`
	SessionID string  `json:"session_id"`
	RequestID string  `json:"request_id,omitempty"`
	Status    string  `json:"status"`
	Epoch     string  `json:"epoch,omitempty"`
	EndSeq    int     `json:"end_seq"`
	Frames    []Frame `json:"frames"`
}

// Fill snapshots retained frames only when their sequence chain is complete.
func (reply *ReplayReply) Fill(currentEpoch string, frames []Frame, epoch string, after int) {
	if len(frames) == 0 || !frames[0].Full || frames[0].Seq < 1 {
		return
	}
	first := frames[0].Seq
	for i, f := range frames {
		if f.Seq != first+i {
			return
		}
	}
	reply.Epoch, reply.EndSeq = currentEpoch, frames[len(frames)-1].Seq
	if epoch == currentEpoch && after >= first-1 && after <= reply.EndSeq {
		reply.Status = ReplayCaughtUp
		reply.Frames = frames[after-first+1:]
		return
	}
	reply.Status, reply.Frames = ReplayRebuild, frames
}
