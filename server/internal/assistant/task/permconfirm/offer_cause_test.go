package permconfirm_test

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A decision card's offer that cannot be verified names why, so the card can say what to do; naming it opens nothing:
// the offer still takes no mode. An offer blocked for another reason, or none, names no cause.
func TestExecutionOfferSaysWhyItIsUnverified(t *testing.T) {
	offer := func(p assistantwire.TaskPermissionPreview) *assistantwire.TodoExecutionPermission {
		return permconfirm.BuildExecutionOffer(p, "s1", time.Time{}, "")
	}
	for _, tc := range []struct {
		name  string
		in    assistantwire.TaskPermissionPreview
		cause assistantwire.OfferUnverifiedCause
		modes int
	}{
		{"nothing proves the agent", assistantwire.TaskPermissionPreview{Reason: "unverified", UnverifiedCause: assistantwire.PlanUnverifiedCauseAgentUnknown, Requested: proto.ModeBypass}, assistantwire.OfferUnverifiedCauseAgentUnknown, 0},
		{"the computer is away", assistantwire.TaskPermissionPreview{Reason: "unverified", UnverifiedCause: assistantwire.PlanUnverifiedCauseComputerOffline}, assistantwire.OfferUnverifiedCauseComputerOffline, 0},
		{"nothing said", assistantwire.TaskPermissionPreview{Reason: "unverified"}, assistantwire.OfferUnverifiedCauseTargetUnresolved, 0},
		{"the agent's own settings", assistantwire.TaskPermissionPreview{Source: "native"}, assistantwire.OfferUnverifiedCauseAgentSettings, 0},
		{"the agent's own settings, unproven", assistantwire.TaskPermissionPreview{Source: "native", UnverifiedCause: assistantwire.PlanUnverifiedCauseAgentUnknown}, assistantwire.OfferUnverifiedCauseAgentUnknown, 0},
		{"read-only", assistantwire.TaskPermissionPreview{Effective: proto.ModePlan, Reason: "readonly"}, "", 0},
		{"verified", assistantwire.TaskPermissionPreview{Effective: proto.ModeBypass, AllowedModes: []string{proto.ModeDefault, proto.ModeBypass}}, "", 2},
	} {
		if got := offer(tc.in); got.UnverifiedCause != tc.cause || len(got.AllowedModes) != tc.modes {
			t.Errorf("%s: offer %+v, want cause %q and %d modes", tc.name, got, tc.cause, tc.modes)
		}
	}
}

// A launcher whose agent nothing proves, on a task nobody gave a permission: the plan card starts it on the agent's own
// settings, and the preview keeps why a decision card cannot grant it a mode.
func TestUnprovenAgentOnItsOwnSettingsKeepsTheCause(t *testing.T) {
	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "box", proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "cc-wrap"},
		models.StartAgent{Agent: "claude", Source: "zshrc"}, false, false, false, "", "", "", "", "", "", nil,
		func() string { return proto.ModeDefault }, func() bool { return true })
	if !permconfirm.IsNativeConfirmation(p) || p.UnverifiedCause != assistantwire.PlanUnverifiedCauseAgentUnknown {
		t.Fatalf("preview = %+v, want the agent's own settings with cause %s", p, assistantwire.PlanUnverifiedCauseAgentUnknown)
	}
}

// Whatever the preview, an offer names a cause an app knows exactly when it is unverified, and then takes no mode.
func TestExecutionOfferCauseNeverOpensAMode(t *testing.T) {
	word := func(r *rapid.T, name string, words ...string) string { return rapid.SampledFrom(words).Draw(r, name) }
	rapid.Check(t, func(r *rapid.T) {
		offer := permconfirm.BuildExecutionOffer(assistantwire.TaskPermissionPreview{
			Reason:          word(r, "reason", "", "unverified", "unsupported", "readonly", "scope_changed"),
			Source:          word(r, "source", "device", "native", "launcher", "role"),
			UnverifiedCause: rapid.SampledFrom(append([]assistantwire.PlanUnverifiedCause{""}, assistantwire.PlanUnverifiedCauses...)).Draw(r, "cause"),
			Requested:       word(r, "requested", "", proto.ModePlan, proto.ModeDefault, proto.ModeBypass),
			Effective:       word(r, "effective", "", proto.ModePlan, proto.ModeDefault, proto.ModeBypass),
			AllowedModes:    rapid.SliceOfN(rapid.SampledFrom([]string{proto.ModeDefault, "auto", proto.ModeBypass}), 0, 3).Draw(r, "modes"),
		}, "s1", time.Time{}, "")
		if (offer.UnverifiedCause != "") != (offer.Reason == "unverified") || offer.UnverifiedCause != "" && (len(offer.AllowedModes) != 0 || !offer.UnverifiedCause.Valid()) {
			r.Fatalf("offer %+v", offer)
		}
	})
}

// A card whose task moved on to another conversation or folder says so rather than keeping its old offer.
func TestOutdatedCardSaysSo(t *testing.T) {
	kept := []assistantwire.TodoDecisionOption{{Label: "Allow", ExecutionPermission: &assistantwire.TodoExecutionPermission{Mode: proto.ModeBypass, Workspace: "/code/app", AllowedModes: []string{proto.ModeBypass}}}}
	for name, now := range map[string]*assistantwire.TodoExecutionPermission{"no offer now": nil, "another folder": {Mode: proto.ModeBypass, Workspace: "/code/other", AllowedModes: []string{proto.ModeBypass}}} {
		got := permconfirm.RefreshAskOptionOffers(t.Context(), "todo_1", kept, func() *assistantwire.TodoExecutionPermission { return now })[0].ExecutionPermission
		if got.UnverifiedCause != assistantwire.OfferUnverifiedCauseCardOutdated || got.Reason != "unverified" || len(got.AllowedModes) != 0 {
			t.Errorf("%s: offer %+v, want %s", name, got, assistantwire.OfferUnverifiedCauseCardOutdated)
		}
	}
}
