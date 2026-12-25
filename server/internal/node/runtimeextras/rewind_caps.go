package runtimeextras

import "github.com/nwverse/persona/server/internal/proto"

// NarrowRewind is a runtime row's caps with only the rewinding it has: none when disabled, never of files for an assistant
// conversation, and never to any point, which is the node's own word for Claude Code conversations. caps itself, which rows
// share, is not changed.
func NarrowRewind(caps *proto.SessionCapabilities, disabled, assistant bool) *proto.SessionCapabilities {
	clearRewind := disabled && (caps.Rewind == nil || *caps.Rewind || caps.EditInPlace)
	clearCode := (disabled || assistant) && (caps.RewindCode == nil || *caps.RewindCode)
	if !clearRewind && !clearCode && !caps.RewindAnyPoint {
		return caps
	}
	cp := *caps
	cp.RewindAnyPoint = false
	if disabled {
		cp.Rewind, cp.EditInPlace = proto.Bool(false), false
	}
	if disabled || assistant {
		cp.RewindCode = proto.Bool(false)
	}
	return &cp
}
