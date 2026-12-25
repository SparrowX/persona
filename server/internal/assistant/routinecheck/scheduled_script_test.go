package routinecheck

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

type scriptCapDevices map[string]map[string]bool

func (d scriptCapDevices) NodeAnnounced(id, capability string) bool {
	return d[id][capability]
}

func TestScheduledScriptCapabilityNegotiation(t *testing.T) {
	devs := scriptCapDevices{
		"modern": {nodeproto.ScheduledScript: true, nodeproto.ParkWatch: true},
		"legacy": {nodeproto.ParkWatch: true},
	}
	if !ScheduledScriptCapable("modern", devs) {
		t.Fatal("modern node announcing scheduled_script_v1 was refused")
	}
	if err := RequireScheduledScriptCapability("modern", devs); err != nil {
		t.Fatalf("modern node refused: %v", err)
	}
	for _, tc := range []struct {
		name    string
		machine string
		devices any
	}{
		{"legacy_node", "legacy", devs},
		{"unknown_machine", "missing", devs},
		{"empty_machine", "", devs},
		{"nil_devices", "modern", nil},
		{"non_announcer", "modern", struct{}{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ScheduledScriptCapable(tc.machine, tc.devices) {
				t.Fatalf("%s unexpectedly reported capable", tc.name)
			}
			if err := RequireScheduledScriptCapability(tc.machine, tc.devices); !errors.Is(err, ErrScheduledScriptUnavailable) {
				t.Fatalf("%s: got err=%v, want ErrScheduledScriptUnavailable", tc.name, err)
			}
		})
	}
}
