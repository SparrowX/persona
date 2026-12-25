package models

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sessionRelayHost struct {
	Host
	c     *Component
	leads map[string]bool
	pin   ModelPick
}

func (h *sessionRelayHost) IsDirectionLead(_ context.Context, sid string) bool {
	return h.leads[sid]
}

func (h *sessionRelayHost) DirectionPinPick(_ context.Context, _, sid string) (ModelPick, bool) {
	if sid == "pinned" {
		return h.pin, true
	}
	return ModelPick{}, false
}

func (h *sessionRelayHost) LogicalAdapterPick(context.Context, string, proto.Session, string) error {
	return nil
}

func (h *sessionRelayHost) SendOnPick(ctx context.Context, machine, sid string, params map[string]any, pick ModelPick, _ i18n.Lang) error {
	if proto.IsExternalLauncher(pick.Launcher) {
		var err error
		ctx, err = h.c.ExternalPickContext(ctx, machine, sid, pick)
		if err != nil {
			return err
		}
	}
	params["launcher"] = pick.Launcher
	if pick.Model != "" {
		params["model"] = pick.Model
	}
	if pick.Effort != "" {
		params["effort"] = pick.Effort
	}
	return h.c.ApplyPickedModel(ctx, params)
}

func newSessionRelayHost(s *Component) *sessionRelayHost {
	h := &sessionRelayHost{
		Host:  s.host,
		c:     s,
		leads: map[string]bool{"lead": true, "pinned": true},
		pin: ModelPick{
			MachineID: "server", Launcher: "claude", Model: "sonnet", Effort: "medium",
		},
	}
	s.host = h
	return h
}

func saveTestPick(t *testing.T, s *Component, sid, launcher, model, effort string) ModelPick {
	t.Helper()
	pick, err := s.PickModelWithSource(t.Context(), sid, "server", proto.ModelPick{
		Launcher: launcher, Model: model, Effort: effort,
	}, i18n.En, assistantwire.ModelPickSourceChat)
	if err != nil {
		t.Fatalf("save %s pick: %v", sid, err)
	}
	return pick
}

func TestSupervisionRelayKeepsSessionExecution(t *testing.T) {
	s, f := pickFixtureM8(t)
	ctx := t.Context()
	f.setSessions("server",
		proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "lead", Assistant: true, Launcher: "claude"},
		proto.Session{SessionID: "pinned", Assistant: true, Launcher: "claude"},
		proto.Session{SessionID: "side", Assistant: true, Launcher: "claude"},
		proto.Session{SessionID: "space", Assistant: true, Launcher: "claude", Space: "family"},
		proto.Session{SessionID: "bg", Assistant: true, Launcher: "claude"},
	)
	newSessionRelayHost(s)
	saveTestPick(t, s, "main", "gw", "m1", "low")
	saveTestPick(t, s, "lead", "claude", "opus", "low")
	saveTestPick(t, s, "side", "claude", "haiku", "low")
	saveTestPick(t, s, "space", "claude", "haiku", "low")
	if err := s.host.Store().PutSetting(ctx, DirectionPinsKey, map[string]assistantwire.ModelDirectionPin{
		"pinned": {DirectionID: "pinned", Provider: "launcher.claude", Model: "sonnet", Effort: "medium"},
	}); err != nil {
		t.Fatalf("seed direction pin: %v", err)
	}
	setModel(t, s, PurposeSupervise, assistantwire.ModelBinding{
		Provider: "launcher.claude", Model: "opus", Effort: "high",
	})

	relay := func(sid, purpose string, supervision bool) map[string]any {
		t.Helper()
		params := map[string]any{
			"session_id":     sid,
			"message_source": &proto.MessageSource{Kind: proto.SourceSupervision},
		}
		if err := s.ApplyRelay(ctx, "server", sid, purpose, supervision, false, params); err != nil {
			t.Fatalf("%s relay: %v", sid, err)
		}
		return params
	}
	assertExecution := func(t *testing.T, params map[string]any, launcher, model, effort string) {
		t.Helper()
		if params["launcher"] != launcher || params["model"] != model || params["effort"] != effort {
			t.Fatalf("execution = %v, want %s/%s/%s", params, launcher, model, effort)
		}
	}

	// Main: owner turn, supervision turn, then owner turn keep the same prefix.
	assertExecution(t, relay("main", PurposeMain, false), "gw", "m1", "low")
	mainSupervision := relay("main", PurposeMain, true)
	assertExecution(t, mainSupervision, "gw", "m1", "low")
	if src, ok := mainSupervision["message_source"].(*proto.MessageSource); ok && src.TurnModel != "" {
		t.Fatalf("main supervision attributed supervisor model %q: %+v", src.TurnModel, src)
	}
	assertExecution(t, relay("main", PurposeMain, false), "gw", "m1", "low")

	// Direction leads use their saved pick or compatibility-checked pin.
	assertExecution(t, relay("lead", "assistant", true), "claude", "opus", "low")
	assertExecution(t, relay("pinned", "assistant", true), "claude", "sonnet", "medium")

	// Ordinary and Space conversations keep their own pick.
	assertExecution(t, relay("side", "assistant", true), "claude", "haiku", "low")
	assertExecution(t, relay("space", "assistant", true), "claude", "haiku", "low")

	// Only the dedicated background supervisor receives PurposeSupervise's binding.
	background := relay("bg", PurposeSupervise, true)
	assertExecution(t, background, "claude", "opus", "high")
	src, ok := background["message_source"].(*proto.MessageSource)
	if !ok || src.TurnModel != "opus" {
		t.Fatalf("background attribution = %#v, want opus", background["message_source"])
	}
}

func TestSupervisionRelayQuotaRevalidatesTheKeptPick(t *testing.T) {
	s, f := pickFixtureM8(t)
	ctx := t.Context()
	reset := time.Now().Add(time.Hour)
	row := proto.Session{
		SessionID: "main", Assistant: true, Launcher: "gw", Model: "m1",
		UpdatedAt:         time.Now(),
		TurnErrorKind:     proto.TurnErrorUsageLimit,
		TurnError:         "usage limit reached",
		TurnErrorResetsAt: &reset,
	}
	f.setSessions("server", row)
	newSessionRelayHost(s)
	saveTestPick(t, s, "main", "gw", "m1", "low")

	params := map[string]any{"session_id": "main"}
	err := s.ApplyRelay(ctx, "server", "main", PurposeMain, true, false, params)
	if wait := RelayWaitUntil(err); !wait.Equal(reset.UTC()) {
		t.Fatalf("first relay err=%v wait=%v, want %v", err, wait, reset.UTC())
	}

	row.TurnErrorKind, row.TurnError, row.TurnErrorResetsAt = "", "", nil
	f.setSessions("server", row)
	if err := s.ApplyRelay(ctx, "server", "main", PurposeMain, true, false, params); err != nil {
		t.Fatalf("quota recovered but retry failed: %v", err)
	}
	if params["launcher"] != "gw" || params["model"] != "m1" {
		t.Fatalf("retry execution = %v, want gw/m1", params)
	}
}

func TestSupervisionRelayExternalPickScope(t *testing.T) {
	s, host, _, launcher := newBotMainExternalFixture(t)
	relay := &sessionRelayHost{Host: s.host, c: s, leads: map[string]bool{}}
	s.host = relay
	saveTestPick(t, s, "main", launcher.Name, "vendor/model-one", "")
	ctx := t.Context()

	params := map[string]any{"session_id": "main"}
	if err := s.ApplyRelay(ctx, "server", "main", PurposeMain, true, false, params); err != nil {
		t.Fatalf("external main pick relay: %v", err)
	}
	execution, ok := params["external"].(*proto.ExternalExecution)
	if !ok || execution.AdapterID != launcher.External.AdapterID || execution.SessionID != "main" {
		t.Fatalf("external scope missing from relay params: %v", params["external"])
	}

	host.externalScope = func(context.Context, string, string) bool { return false }
	revoked := map[string]any{"session_id": "main"}
	err := s.ApplyRelay(ctx, "server", "main", PurposeMain, true, false, revoked)
	var localized *i18n.Message
	if !errors.Is(err, rpc.ErrNotSent) || !errors.As(err, &localized) || localized.Key != "external-adapter.scope_required" {
		t.Fatalf("revoked external scope must fail closed: %v", err)
	}
	if _, ok := revoked["external"]; ok {
		t.Fatalf("revoked external pick mutated execution params: %v", revoked)
	}
}
