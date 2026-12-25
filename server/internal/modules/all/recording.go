//go:build !persona_without_recording && !persona_core_only

package all

import (
	recordingext "github.com/nwverse/persona/server/extensions/recording"
	recordingkbport "github.com/nwverse/persona/server/extensions/recording/kbport"
	recordingsessionport "github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modules/recording"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Compile-time binding of the Core kbdocadapt forwarder to the recording
// extension's narrow store port. kbdocadapt lives in Core and must not import
// the extension port, so the composition root asserts the structural match
// (Wave B2-3a.5, Tracking #34719).
var _ recordingkbport.Store = (*kbdocadapt.Adapter)(nil)

// Compile-time binding of the recordingwire-side domain-neutral port to the
// extension kbport.Store. Both are the same eight-method surface (Commit,
// UpdateBook, PutAsset, GetAsset, ReadSnapshot, ReadPart, ReadBook, List) and
// the Core adapter satisfies it too (Wave B2-5, Tracking #34719): the
// recording module consumes core.KBDoc() directly as recordingkbport.Store.
var _ recordingkbport.Store = (recordingwire.KBDocStore)(nil)
var _ recordingwire.KBDocStore = (*kbdocadapt.Adapter)(nil)

// The candidate room tools read the same ranked earlier material, artifact book and recording metadata as the legacy
// tools without making the legacy Layer the writer. Writers constructed here are request-local and read-only for
// these three methods.
var _ recordinghost.RoomMaterialReader = (*writers.Writers)(nil)

// Compile-time binding of the resident meeting-session service's scalar adapter
// to the recording extension's domain-neutral session port (Wave B3, S2,
// PR-B3-6). The adapter lives in meetingsessionapp (the adapter layer cannot
// import application and application already imports the adapt mapping), uses
// only basic types and never imports the extension; this root is the one place
// the structural match is asserted.
var _ recordingsessionport.Port = (*meetingsessionapp.PortAdapter)(nil)

// The recording module: its layer, which the assistant reaches through internal/recordinghost.
func init() {
	modules = append(modules, recording.Module{})
	recordinghost.Provide(recording.Module{}.Info().ID,
		func(h recordinghost.Host, knobs *recordinghost.Knobs) recordinghost.Layer {
			return recording.New(h, knobs)
		},
		func(core recordingwire.Core) recordinghost.RoomMaterialReader { return writers.New(core, nil) })

	// Standard extension registration for recording (Tracking #34719, #36339 Wave C6).
	// Wave C5e made the candidate the default writer when assistant.recording_writer is absent, and Wave C6
	// publishes the standalone official marketplace package under extensions/recording/ and opens controlled
	// built-in-to-market handoff (DisableBuiltinHandoff: false, AutoHandoff: true). The legacy recordinghost
	// seam above stays linked until Wave C7 retires internal/modules/recording.
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module:           "recording",
		Subcommand:       "recording",
		Summary:          "Run the recording standard extension",
		Manifest:         recordingext.Manifest,
		Run:              recordingext.Run,
		EnabledByDefault: true,
		AutoHandoff:      true,
	})
}
