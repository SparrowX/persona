package orca

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClosedRow is the row of a chat closed in Orca, from the book: not running, its content read as when it was open,
// and a message to it opens it in Orca again. Nothing else is offered on it.
func ClosedRow(e Entry) *orcawire.SessionRow {
	updated := time.UnixMilli(max(e.Updated, e.Seen)).UTC()
	row := &orcawire.SessionRow{SessionID: orcawire.SessionID(e.Persona), Title: orcahost.ChatTitle(e), Cwd: e.Cwd,
		Status: proto.StatusOffline, UpdatedAt: updated, Rev: max(e.Updated, e.Seen), SpaceID: orcawire.SpaceID(e.Space),
		SpaceName: firstOf(e.SpaceName, SpaceLabel(e.Branch, e.Cwd)),
		Capabilities: &orcawire.SessionCaps{
			Modes:        orcawire.CapNotOffered,
			Model:        orcawire.CapNotOffered,
			QueueEdit:    orcawire.CapNotOffered,
			QueueSendNow: orcawire.CapNotOffered,
			Rewind:       false,
		}}
	orcahost.AgentFields(row, e.Agent, e.Provider)
	if e.Parent != "" {
		row.ParentSpaceID = orcawire.SpaceID(e.Parent)
	}
	return row
}
