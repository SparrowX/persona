package schedule

import (
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// WorkspaceDirectionNotes builds the workspace projection's notes revision.
// The ownership fence reads the same projection the module exposes.
func WorkspaceDirectionNotes(notes string, at *time.Time) modapi.WorkspaceDirectionNotes {
	out := modapi.WorkspaceDirectionNotes{Notes: notes}
	if at != nil {
		out.NotesAt = &modapi.WorkspaceNotesRevision{Time: *at}
	}
	return out
}
