package agentexec_test

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"pgregory.net/rapid"
)

// TestRapidDynamicModelInvokerAdmissionNeverCrossesRuntime generates independent
// capability and revocation states for several runtimes. A selected runtime may
// use only its own live pair; family-only lookup is the sole path allowed to
// choose among descriptors sharing an alias.
func TestRapidDynamicModelInvokerAdmissionNeverCrossesRuntime(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(rt, "runtimeCount")
		type driverState struct {
			runtime string
			valid   bool
		}
		states := make([]driverState, 0, n)
		valid := map[string]bool{}
		var registry agentexec.Registry

		for i := 0; i < n; i++ {
			runtime := fmt.Sprintf("ext.acme.r%d", i)
			invocation := rapid.Bool().Draw(rt, runtime+" invocation")
			modelRun := rapid.Bool().Draw(rt, runtime+" modelRun")
			descriptorPresent := rapid.Bool().Draw(rt, runtime+" descriptorPresent")
			invokerPresent := rapid.Bool().Draw(rt, runtime+" invokerPresent")
			revokeDescriptor := rapid.Bool().Draw(rt, runtime+" revokeDescriptor")
			revokeInvoker := rapid.Bool().Draw(rt, runtime+" revokeInvoker")

			desc := dynamicModelDescriptor(runtime, invocation, modelRun)
			desc.Presentation.Aliases = []string{"shared-agent"}
			key := agentexec.AdapterKey{Family: agentexec.Family(runtime), Protocol: agentexec.ProtocolCLI}
			if descriptorPresent {
				handle, err := registry.Descriptors.RegisterDynamic(key, desc)
				if err != nil {
					rt.Fatalf("register descriptor %s: %v", runtime, err)
				}
				if revokeDescriptor && !registry.Descriptors.Unregister(handle) {
					rt.Fatalf("revoke descriptor %s failed", runtime)
				}
			}
			if invokerPresent {
				handle, err := registry.ModelInvokers.RegisterDynamic(key, invoker{})
				if err != nil {
					rt.Fatalf("register invoker %s: %v", runtime, err)
				}
				if revokeInvoker && !registry.ModelInvokers.Unregister(handle) {
					rt.Fatalf("revoke invoker %s failed", runtime)
				}
			}
			ok := descriptorPresent && invokerPresent && invocation && modelRun && !revokeDescriptor && !revokeInvoker
			states = append(states, driverState{runtime: runtime, valid: ok})
			valid[runtime] = ok
		}

		for _, state := range states {
			_, _, key, ok := agentexec.LookupDynamicModelInvoker(&registry, state.runtime, "shared-agent")
			if ok != state.valid {
				rt.Fatalf("runtime %s admission = %v, want %v (key %v)", state.runtime, ok, state.valid, key)
			}
			if ok && key.Family != agentexec.Family(state.runtime) {
				rt.Fatalf("runtime %s selected different key %v", state.runtime, key)
			}
		}
		if _, _, key, ok := agentexec.LookupDynamicModelInvoker(&registry, "ext.acme.absent", "shared-agent"); ok {
			rt.Fatalf("absent runtime selected key %v through family fallback", key)
		}

		anyValid := false
		for _, state := range states {
			anyValid = anyValid || state.valid
		}
		_, _, key, ok := agentexec.LookupDynamicModelInvoker(&registry, "", "shared-agent")
		if ok != anyValid {
			rt.Fatalf("family-only admission = %v, want %v", ok, anyValid)
		}
		if ok && !valid[string(key.Family)] {
			rt.Fatalf("family-only lookup selected invalid key %v", key)
		}
	})
}
