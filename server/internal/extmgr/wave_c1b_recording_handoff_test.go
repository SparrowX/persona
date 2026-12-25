package extmgr

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestWaveC1bRecordingHandoffSealed drives the real standard-builtin registration
// path (Manager.addStandardBuiltin) for the recording descriptor registered by
// the composition root (linked by modules_link_test.go). In Wave C6, market
// handoff (manual and controlled AutoHandoff) is open while legacy writer
// selection still keeps the candidate process sealed until candidate mode is active.
func TestWaveC1bRecordingHandoffSealed(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	index := slices.IndexFunc(standards, func(desc builtinext.StandardExtension) bool {
		return desc.Subcommand == "recording"
	})
	if index < 0 {
		// Trimmed builds exclude internal/modules/all/recording.go; the trimmed
		// contract suite in internal/modules/all covers that absence.
		t.Skip("recording standard built-in absent from this build")
	}
	desc := standards[index]
	if !desc.EnabledByDefault {
		t.Fatal("recording must be enabled by default after the Wave C5e flip")
	}
	if desc.DisableBuiltinHandoff || !desc.AutoHandoff {
		t.Fatalf("recording handoff flags changed: DisableBuiltinHandoff=%v AutoHandoff=%v",
			desc.DisableBuiltinHandoff, desc.AutoHandoff)
	}

	manager := newTestManagerWithModules(t, moduleswitch.Set{})
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := manager.addStandardBuiltin(registry, desc); err != nil {
		t.Fatalf("addStandardBuiltin(recording): %v", err)
	}

	installed := registry.Get("recording")
	if installed == nil {
		t.Fatal("recording built-in was not registered")
	}
	if installed.Record.Enabled {
		t.Fatal("legacy selection must keep the recording candidate sealed even though its compiled default is on")
	}
	if err := registry.CheckEnable(t.Context(), recordingExtensionID, true); !errors.Is(err, errRecordingCandidateOff) {
		t.Fatalf("enabling the candidate = %v, want the legacy-selection hard-off reason", err)
	}
	// While legacy writer selection holds KeepOff on the candidate, CanHandoffBuiltin stays fail-closed (false)
	// so no market package can replace a sealed candidate; AutoBuiltinHandoffOptedIn reflects the descriptor's Wave C6 opt-in.
	if registry.CanHandoffBuiltin("recording") {
		t.Error("CanHandoffBuiltin(recording) must stay false while legacy writer selection holds KeepOff")
	}
	if !registry.AutoBuiltinHandoffOptedIn("recording") {
		t.Error("AutoBuiltinHandoffOptedIn(recording) must be true in Wave C6")
	}
}

func TestRecordingC5eCandidateSelectionKeepsBuiltinEnabled(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	index := slices.IndexFunc(standards, func(desc builtinext.StandardExtension) bool {
		return desc.Subcommand == "recording"
	})
	if index < 0 {
		t.Skip("recording standard built-in absent from this build")
	}
	manager := newTestManagerWithModules(t, moduleswitch.Set{})
	manager.opts.RecordingRuntime = meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := manager.addStandardBuiltin(registry, standards[index]); err != nil {
		t.Fatalf("addStandardBuiltin(recording): %v", err)
	}
	installed := registry.Get("recording")
	if installed == nil || !installed.Record.Enabled {
		t.Fatalf("candidate selection left the default built-in disabled: %+v", installed)
	}
	if !registry.CanHandoffBuiltin("recording") {
		t.Fatal("CanHandoffBuiltin(recording) must be true when candidate writer is selected in Wave C6")
	}
	if !registry.AutoBuiltinHandoffOptedIn("recording") {
		t.Fatal("AutoBuiltinHandoffOptedIn(recording) must be true in Wave C6")
	}
	if !recordingRuntimeEnabled("mail", true) || recordingRuntimeEnabled("mail", false) {
		t.Fatal("the recording-only seal changed another extension's enabled state")
	}
}
