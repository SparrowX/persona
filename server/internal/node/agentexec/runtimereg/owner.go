package runtimereg

import "github.com/nwverse/persona/server/internal/proto"

// LiveSessionRow reports whether a runtime session row is an active,
// non-archived conversation.
func LiveSessionRow(s proto.Session) bool {
	return s.SessionID != "" && !s.Archived && !s.IsDeleted() && s.Status != proto.StatusOffline
}

// StartedHere reports whether a row is a session the runtime has, not one it
// lists only while starting or after that start failed (#8130). Only the former
// is remembered as the runtime's: a Claude session whose takeover failed is this
// machine's own again once its row leaves the list, so its next message takes it
// over again and its pages are its transcript's, rather than everything going on
// to a runtime that has no such session.
func StartedHere(s proto.Session) bool {
	return !s.Starting && s.StartError == ""
}
