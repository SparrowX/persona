package remotedriver

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBridgeDetachRevokesDynamicModelRunAdmission(t *testing.T) {
	r := &agentexec.Registry{}
	b := NewBridge(r)
	const runtime = "ext.acme.model"
	descriptor := &proto.DriverDescriptorWire{
		Uses:      &proto.DriverUsesWire{ModelInvocation: true},
		Behaviors: &proto.DriverBehaviorsWire{ModelRun: true},
	}
	hello := NewHello(runtime, "acme", "", "Acme", Capabilities{}.WithModelInvoke(true), descriptor)
	reg, err := b.Attach(newFakeConn(), hello)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if invoker, desc, key, ok := agentexec.LookupDynamicModelInvoker(r, runtime, "acme"); !ok || invoker == nil || key != testKey(runtime) || !desc.Uses.ModelInvocation {
		t.Fatalf("attached driver admission = invoker %v, desc %+v, key %v, ok %v", invoker, desc, key, ok)
	}

	reg.Detach()
	if _, _, _, ok := agentexec.LookupDynamicModelInvoker(r, runtime, "acme"); ok {
		t.Fatal("driver remained admitted after detach")
	}
}

func TestBridgeWithoutModelInvokeCapabilityDoesNotAdmit(t *testing.T) {
	r := &agentexec.Registry{}
	b := NewBridge(r)
	const runtime = "ext.acme.noinvoke"
	descriptor := &proto.DriverDescriptorWire{
		Uses:      &proto.DriverUsesWire{ModelInvocation: true},
		Behaviors: &proto.DriverBehaviorsWire{ModelRun: true},
	}
	reg, err := b.Attach(newFakeConn(), NewHello(runtime, "acme", "", "Acme", Capabilities{}, descriptor))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer reg.Detach()
	if _, _, _, ok := agentexec.LookupDynamicModelInvoker(r, runtime, "acme"); ok {
		t.Fatal("driver without the model-invoke capability was admitted")
	}
}
