package devices_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSessionWritePreflightCoversKeyedAndFollowupMethods(t *testing.T) {
	d := devices.NewPreflightTestDevices()
	for _, method := range []string{assistantwire.DeviceSessionSend, devicewire.MethodResumeSessionOnce, devicewire.MethodStartBackendSession, assistantwire.DeviceAssistantAnswerAgain, assistantwire.DeviceAssistantResumeTurn} {
		t.Run(method, func(t *testing.T) {
			if _, err := d.CallNode(t.Context(), "absent", method, nil); !errors.Is(err, devices.ErrNoMachine) || !errors.Is(err, rpc.ErrNotSent) {
				t.Fatalf("local preflight: %v", err)
			}
			_, err := d.Call(t.Context(), devicewire.NodeCall{MachineID: "absent", Method: method})
			if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != devicewire.CodeNoDevice || !buswire.NotDispatched(err) {
				t.Fatalf("relayed preflight: %v", err)
			}
		})
	}
}
