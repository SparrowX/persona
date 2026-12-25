package models

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func hubDynamicDriver(invocation, modelRun bool) *proto.DriverDescriptorWire {
	return &proto.DriverDescriptorWire{
		Uses:      &proto.DriverUsesWire{ModelInvocation: invocation},
		Behaviors: &proto.DriverBehaviorsWire{ModelRun: modelRun},
	}
}

func TestModelRunLauncherSupportedDynamicContractAndForgery(t *testing.T) {
	valid := proto.Launcher{
		Name: "acme-local", Source: "ext.acme", Agent: "acme", ModelRun: true,
		Driver: hubDynamicDriver(true, true),
	}
	if !modelRunLauncherSupported(valid) {
		t.Fatal("verified dynamic launcher was rejected")
	}
	cases := []struct {
		name   string
		mutate func(*proto.Launcher)
	}{
		{name: "missing model run bit", mutate: func(l *proto.Launcher) { l.ModelRun = false }},
		{name: "missing driver", mutate: func(l *proto.Launcher) { l.Driver = nil }},
		{name: "missing uses", mutate: func(l *proto.Launcher) { l.Driver.Uses = nil }},
		{name: "missing invocation", mutate: func(l *proto.Launcher) { l.Driver.Uses.ModelInvocation = false }},
		{name: "missing behaviors", mutate: func(l *proto.Launcher) { l.Driver.Behaviors = nil }},
		{name: "missing model run behavior", mutate: func(l *proto.Launcher) { l.Driver.Behaviors.ModelRun = false }},
		{name: "remote agent", mutate: func(l *proto.Launcher) { l.RemoteAgent = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := valid
			l.Driver = hubDynamicDriver(true, true)
			tc.mutate(&l)
			if modelRunLauncherSupported(l) {
				t.Fatalf("forged or incomplete dynamic launcher admitted: %+v", l)
			}
		})
	}

	// Existing built-in provenance is unchanged.
	builtin := []struct {
		name string
		l    proto.Launcher
		want bool
	}{
		{name: "built-in agy companion", l: proto.Launcher{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true}, want: true},
		{name: "local agy sign-in", l: proto.Launcher{Name: "local-agy", Source: "agy", Agent: "agy", ModelRun: true}, want: true},
		{name: "unverified agy runtime", l: proto.Launcher{Name: "paseo-agy", Source: "paseo", Agent: "agy"}, want: false},
		{name: "runtime codex remains closed", l: proto.Launcher{Name: "paseo-codex", Source: "paseo", Agent: "codex"}, want: false},
		{name: "shell codex remains allowed", l: proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"}, want: true},
	}
	for _, tc := range builtin {
		if got := modelRunLauncherSupported(tc.l); got != tc.want {
			t.Errorf("%s support = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLauncherViewsAdmitVerifiedDynamicModelRunMachines(t *testing.T) {
	s, f := discoveredTestService(t)
	s.discoveredAllowAll = true
	ctx := context.Background()
	valid := proto.Launcher{
		Name: "acme-model", Source: "ext.acme", Agent: "acme", ModelRun: true,
		Driver: hubDynamicDriver(true, true),
	}
	forged := proto.Launcher{
		Name: "acme-forged", Source: "ext.acme", Agent: "acme", ModelRun: true,
		Driver: hubDynamicDriver(true, false),
	}
	remote := valid
	remote.Name = "acme-remote"
	remote.RemoteAgent = true
	remote.Agent = "agy"
	launchers := []proto.Launcher{valid, forged, remote}
	zshrc := []ZshrcLaunchers{{MachineID: "box-a", Launchers: launchers}}

	views := s.LauncherViewsFrom(ctx, zshrc, nil)
	byName := map[string]LauncherView{}
	for _, v := range views {
		byName[v.Name] = v
	}
	got := byName["acme-model"]
	if !slices.Equal(got.ModelRunMachines, []string{"box-a"}) {
		t.Fatalf("dynamic ModelRunMachines = %v, want [box-a] (view %+v)", got.ModelRunMachines, got)
	}
	if !got.modelRun || got.driver == nil || !got.modelRunSupported() {
		t.Fatalf("dynamic view lost its admission facts: %+v", got)
	}
	if _, exists := byName["acme-forged"]; exists {
		if len(byName["acme-forged"].ModelRunMachines) != 0 {
			t.Fatalf("forged launcher admitted on machines: %v", byName["acme-forged"].ModelRunMachines)
		}
	}
	if remoteView := byName["acme-remote"]; len(remoteView.ModelRunMachines) != 0 {
		t.Fatalf("remote dynamic launcher admitted on machines: %v", remoteView.ModelRunMachines)
	}

	// Warm the same snapshot used by modelRunView and the provider list.
	f.zshrc["box-a"] = launchers
	s.models.ZshrcMu.Lock()
	s.models.Zshrc = f.zshrc
	s.models.ZshrcMu.Unlock()
	if status := s.modelRunView(ctx, "acme-model", "box-a"); status != modelRunViewSupported {
		t.Fatalf("modelRunView dynamic status = %+v, want supported", status)
	}
	if status := s.modelRunView(ctx, "acme-forged", "box-a"); status == modelRunViewSupported {
		t.Fatal("modelRunView admitted a launcher without the model-run behavior")
	}

	var provider ModelProvider
	for _, p := range s.ModelProviders(ctx) {
		if p.ID == "launcher.acme-model" {
			provider = p
			break
		}
	}
	if provider.ID == "" {
		t.Fatal("dynamic launcher missing from model providers")
	}
	if !slices.Contains(provider.modelRunMachines, "box-a") || !provider.modelRunSupported() {
		t.Fatalf("provider model-run facts = machines %v, modelRun %v, driver %+v", provider.modelRunMachines, provider.modelRun, provider.driver)
	}
	purpose := ModelPurpose{ID: "kb", Kind: "api", MachineID: "box-a"}
	if !s.ModelProviderCompatible(purpose, provider, nil) {
		t.Fatal("dynamic provider is incompatible with an API purpose on its verified machine")
	}

	configured := assistantwire.ConfiguredLauncher{Launcher: valid}
	if !s.ModelLauncherCompatible(purpose, configured, nil) {
		t.Fatal("current configured dynamic launcher was rejected for an API purpose")
	}
	configured.Driver = hubDynamicDriver(true, false)
	if s.ModelLauncherCompatible(purpose, configured, nil) {
		t.Fatal("configured dynamic launcher without ModelRun behavior was admitted")
	}
}
