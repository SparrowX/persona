package agyinput

import "github.com/nwverse/persona/server/internal/proto"

// ClearModelControls strips model, effort and permission controls from a row's capabilities and efforts in place:
// an agy conversation held by an external terminal takes messages only, since agy has no remote mode switch (#40108).
func ClearModelControls(s *proto.Session) {
	s.Efforts = nil
	if s.Capabilities == nil {
		return
	}
	caps := *s.Capabilities
	caps.Model, caps.Modes, caps.PermissionModes, caps.ModelQueue = proto.Bool(false), proto.Bool(false), 0, false
	s.Capabilities = &caps
}
