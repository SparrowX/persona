package modruntime

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestActivationEpochBumpsOnUnloadReload(t *testing.T) {
	var r Runtime
	info := testInfo("hot")
	info.HotReload = true
	module := testModule{info, func(modapi.Host) error { return nil }}
	r.Load([]modapi.Module{module}, nil, modapi.Ports{}, nil, identity, t.Logf)

	if got := r.Current().Activation("hot"); got != 1 {
		t.Fatalf("first activation = %d, want 1", got)
	}
	publish := func(disabled bool) {
		off := []string(nil)
		if disabled {
			off = []string{"hot"}
		}
		if err := r.Publish(settings.ModuleSwitch{Disabled: off}, func(bool) {}); err != nil {
			t.Fatalf("publish disabled=%v: %v", disabled, err)
		}
	}

	publish(true)
	if got := r.Current().Activation("hot"); got != 0 {
		t.Fatalf("unloaded activation = %d, want 0", got)
	}
	publish(false)
	if got := r.Current().Activation("hot"); got != 2 {
		t.Fatalf("reloaded activation = %d, want 2", got)
	}
}
