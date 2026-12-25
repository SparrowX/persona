package agentexec_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func dynamicModelDescriptor(runtime string, invocation, modelRun bool) agentexec.DriverDescriptor {
	return agentexec.DriverDescriptor{
		Identity: agentexec.Identity{
			Family:    agentexec.Family(runtime),
			RuntimeID: agentexec.RuntimeID(runtime),
		},
		Vocabulary: agentexec.Vocabulary{
			EffortLevels:    []agentexec.EffortLevel{agentexec.EffortLevelHigh},
			AllowAutoEffort: true,
		},
		Uses:      agentexec.Uses{ModelInvocation: invocation},
		Behaviors: agentexec.SessionBehaviors{ModelRun: modelRun},
	}
}

func registerDynamicModelDriver(t *testing.T, r *agentexec.Registry, runtime string, desc agentexec.DriverDescriptor) (agentexec.AdapterKey, agentexec.Handle, agentexec.Handle) {
	t.Helper()
	key := agentexec.AdapterKey{Family: agentexec.Family(runtime), Protocol: agentexec.ProtocolCLI}
	descriptorHandle, err := r.Descriptors.RegisterDynamic(key, desc)
	if err != nil {
		t.Fatalf("register descriptor: %v", err)
	}
	invokerHandle, err := r.ModelInvokers.RegisterDynamic(key, invoker{})
	if err != nil {
		t.Fatalf("register invoker: %v", err)
	}
	return key, descriptorHandle, invokerHandle
}

func TestLookupDynamicModelInvokerRequiresLiveVerifiedPair(t *testing.T) {
	cases := []struct {
		name       string
		invocation bool
		modelRun   bool
		invoker    bool
		builtin    bool
	}{
		{name: "missing model invocation", modelRun: true, invoker: true},
		{name: "missing model run behavior", invocation: true, invoker: true},
		{name: "missing invoker", invocation: true, modelRun: true},
		{name: "built-in registrations do not qualify", invocation: true, modelRun: true, invoker: true, builtin: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r agentexec.Registry
			key := agentexec.AdapterKey{Family: "ext.acme.plugin", Protocol: agentexec.ProtocolCLI}
			desc := dynamicModelDescriptor("ext.acme.plugin", tc.invocation, tc.modelRun)
			if tc.builtin {
				if err := r.Descriptors.Register(key, desc); err != nil {
					t.Fatal(err)
				}
				if err := r.ModelInvokers.Register(key, invoker{}); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := r.Descriptors.RegisterDynamic(key, desc); err != nil {
					t.Fatal(err)
				}
				if tc.invoker {
					if _, err := r.ModelInvokers.RegisterDynamic(key, invoker{}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got, _, gotKey, ok := agentexec.LookupDynamicModelInvoker(&r, "ext.acme.plugin", "acme"); ok {
				t.Fatalf("lookup = %v, %v, true; want fail-closed miss at %v", got, gotKey, key)
			}
		})
	}
}

func TestLookupDynamicModelInvokerMatchesSameKeyAndFamilyFallback(t *testing.T) {
	var r agentexec.Registry
	const runtime = "ext.acme.plugin"
	key, _, _ := registerDynamicModelDriver(t, &r, runtime, dynamicModelDescriptor(runtime, true, true))

	got, desc, gotKey, ok := agentexec.LookupDynamicModelInvoker(&r, runtime, "ignored-family")
	if !ok || got == nil || gotKey != key || desc.Identity.RuntimeID != agentexec.RuntimeID(runtime) {
		t.Fatalf("runtime lookup = invoker %v, desc %+v, key %v, ok %v", got, desc, gotKey, ok)
	}
	answer, err := got.Invoke(context.Background(), agentexec.ModelInvokeRequest{Params: proto.ModelRunParams{Prompt: "hello"}})
	if err != nil || answer.Text != "hello" {
		t.Fatalf("invoker answer = %+v, err %v", answer, err)
	}

	got, _, gotKey, ok = agentexec.LookupDynamicModelInvoker(&r, "not-connected", runtime)
	if ok || got != nil {
		t.Fatalf("missing selected runtime fell back to another family at %v", gotKey)
	}
	got, _, gotKey, ok = agentexec.LookupDynamicModelInvoker(&r, "", runtime)
	if !ok || got == nil || gotKey != key {
		t.Fatalf("family-only fallback = invoker %v, key %v, ok %v", got, gotKey, ok)
	}

	if got, _, _, ok := agentexec.LookupDynamicModelInvoker(nil, runtime, runtime); ok || got != nil {
		t.Fatal("nil registry admitted a dynamic invoker")
	}
}

func TestLookupDynamicModelInvokerDoesNotCrossRuntimeFamily(t *testing.T) {
	var r agentexec.Registry
	const selected = "ext.acme.selected"
	const other = "ext.acme.other"
	selectedDesc := dynamicModelDescriptor(selected, false, true)
	selectedDesc.Presentation.Aliases = []string{"shared-agent"}
	otherDesc := dynamicModelDescriptor(other, true, true)
	otherDesc.Presentation.Aliases = []string{"shared-agent"}
	registerDynamicModelDriver(t, &r, selected, selectedDesc)
	otherKey, _, _ := registerDynamicModelDriver(t, &r, other, otherDesc)

	if invoker, _, key, ok := agentexec.LookupDynamicModelInvoker(&r, selected, "shared-agent"); ok {
		t.Fatalf("selected invalid runtime received other runtime invoker at %v: %v", key, invoker)
	}
	if _, _, key, ok := agentexec.LookupDynamicModelInvoker(&r, "", "shared-agent"); !ok || key != otherKey {
		t.Fatalf("family-only lookup did not select the sole valid shared driver: key %v, ok %v", key, ok)
	}
}

func TestLookupDynamicModelInvokerRevokesOnEitherTableDisconnect(t *testing.T) {
	var r agentexec.Registry
	const runtime = "ext.acme.plugin"
	_, descriptorHandle, invokerHandle := registerDynamicModelDriver(t, &r, runtime, dynamicModelDescriptor(runtime, true, true))

	if !r.ModelInvokers.Unregister(invokerHandle) {
		t.Fatal("revoke invoker failed")
	}
	if _, _, _, ok := agentexec.LookupDynamicModelInvoker(&r, runtime, runtime); ok {
		t.Fatal("lookup survived invoker revocation")
	}

	if _, err := r.ModelInvokers.RegisterDynamic(agentexec.AdapterKey{Family: runtime, Protocol: agentexec.ProtocolCLI}, invoker{}); err != nil {
		t.Fatal(err)
	}
	if !r.Descriptors.Unregister(descriptorHandle) {
		t.Fatal("revoke descriptor failed")
	}
	if _, _, _, ok := agentexec.LookupDynamicModelInvoker(&r, runtime, runtime); ok {
		t.Fatal("lookup survived descriptor revocation")
	}
}

func TestValidateDynamicModelEffortUsesDescriptorVocabulary(t *testing.T) {
	desc := dynamicModelDescriptor("ext.acme.plugin", true, true)
	for _, effort := range []string{"", "high", "auto"} {
		if err := agentexec.ValidateDynamicModelEffort(desc, effort); err != nil {
			t.Errorf("ValidateDynamicModelEffort(%q) = %v, want nil", effort, err)
		}
	}
	for _, effort := range []string{"low", "not-an-effort"} {
		if err := agentexec.ValidateDynamicModelEffort(desc, effort); err == nil {
			t.Errorf("ValidateDynamicModelEffort(%q) accepted an unsupported effort", effort)
		}
	}
}

func TestTypedLaunchersMarkOnlyVerifiedDynamicRuntimeModelRun(t *testing.T) {
	var r agentexec.Registry
	good := "ext.acme.good"
	bad := "ext.acme.bad"
	registerDynamicModelDriver(t, &r, good, dynamicModelDescriptor(good, true, true))
	registerDynamicModelDriver(t, &r, bad, dynamicModelDescriptor(bad, true, false))

	list := []proto.Launcher{
		{Name: "good-local", Source: good, Agent: "acme"},
		{Name: "bad-local", Source: bad, Agent: "acme", ModelRun: true},
		{Name: "shell-acme", Source: "zshrc", Agent: good},
		{Name: "legacy-agy", Source: "agy", Agent: "agy", ModelRun: true},
	}
	views := agentexec.TypedLaunchers(list, &r)
	want := map[string]bool{"good-local": true, "bad-local": false, "shell-acme": false, "legacy-agy": true}
	for _, v := range views {
		if v.ModelRun != want[v.Name] {
			t.Errorf("%s ModelRun = %v, want %v", v.Name, v.ModelRun, want[v.Name])
		}
		if v.Driver == nil {
			t.Errorf("%s has no projected driver", v.Name)
		}
	}
}
