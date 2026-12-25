package runtimeextras

import "github.com/nwverse/persona/server/internal/proto"

// TranscriptQueue lists on the row of a working session what waits in its Claude transcript. What waits in the runtime
// itself is on the row already and stays (Orca, T3 Code, #41192): Claude Code has not seen those messages. When nothing
// does, the transcript's queue is what the runtime handed over and Claude has not read. Claude has those, so the runtime
// can neither change them nor send them sooner, and the row does not offer it.
func TranscriptQueue(s *proto.Session, queue []string) {
	if len(s.Queued) > 0 || len(queue) == 0 || s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked {
		return
	}
	s.Queued = queue
	if s.Capabilities != nil {
		caps := *s.Capabilities // rows share it
		caps.QueueEdit, caps.QueueSendNow = proto.Bool(false), proto.Bool(false)
		s.Capabilities = &caps
	}
}
