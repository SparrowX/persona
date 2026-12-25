package channelpace

import (
	"maps"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestModelParamsNameWhatTheOverrideSets(t *testing.T) {
	for _, c := range []struct {
		override *wire.ChannelModelOverride
		want     map[string]any
	}{
		{nil, map[string]any{}},
		{&wire.ChannelModelOverride{Model: "a model"}, map[string]any{"model": "a model"}},
		{
			&wire.ChannelModelOverride{Launcher: "a launcher", Runtime: "a runtime", Model: "a model", Effort: "high", Channel: "a channel"},
			map[string]any{"launcher": "a launcher", "runtime": "a runtime", "model": "a model", "effort": "high", "channel": "a channel"},
		},
	} {
		if got := NewSendSpec("a session", "hi", "m1", false, nil, c.override).ModelParams(); !maps.Equal(got, c.want) {
			t.Errorf("override %+v: params %v, want %v", c.override, got, c.want)
		}
	}
}
