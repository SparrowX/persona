//go:build !persona_without_recording && !persona_core_only

package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// TestRecordingC6HandoffEnabledAndLegacyRollbackLinked pins the Wave C6 state (Tracking #36339): the
// bundled recording standard extension is enabled by default with official marketplace handoff opened
// (DisableBuiltinHandoff=false, AutoHandoff=true), while the legacy recordinghost writer stays linked
// until Wave C7 retires internal/modules/recording.
func TestRecordingC5eHandoffSealedAndLegacyRollbackLinked(t *testing.T) {
	set := moduleswitch.Set{} // zero set: every linked module on

	var desc builtinext.StandardExtension
	found := false
	for _, candidate := range builtinext.StandardExtensions(set) {
		if candidate.Subcommand == recordinghost.ModuleID {
			desc = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatal("recording standard extension is not registered in the full build")
	}
	if !desc.EnabledByDefault {
		t.Error("recording standard extension must be EnabledByDefault=true after the Wave C5e default flip")
	}
	if desc.DisableBuiltinHandoff {
		t.Error("recording must enable explicit built-in handoff in Wave C6")
	}
	if !desc.AutoHandoff {
		t.Error("recording must opt into controlled AutoHandoff in Wave C6")
	}

	// The old writer seam and module remain linked for explicit legacy mode until Wave C7.
	if !recordinghost.InBuild(set) {
		t.Fatal("recordinghost.InBuild is false: the legacy rollback writer seam is no longer provided")
	}
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if !slices.Contains(ids, recordinghost.ModuleID) {
		t.Fatalf("recording module missing from the linked built-in modules: %v", ids)
	}
}
