package claude

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// A line that goes away is emitted as null; only an unchanged line or an ended watch emits nothing.
func TestMergeLiveEmitsTheLineGoingAway(t *testing.T) {
	working := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:05Z"}
	reread := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:06Z"}
	for _, tc := range []struct {
		name     string
		prev, l  *proto.SessionLive
		ended    bool
		wantEmit bool
		wantNull bool
	}{
		{name: "first line", l: working, wantEmit: true},
		{name: "same line read again", prev: working, l: reread},
		{name: "line gone", prev: working, wantEmit: true, wantNull: true},
		{name: "still no line", prev: nil, l: nil},
		{name: "watch ended", prev: working, ended: true},
	} {
		got, emit := mergeLive(tc.prev, tc.l, tc.ended)
		if emit != tc.wantEmit || (emit && (got == nil) != tc.wantNull) {
			t.Errorf("%s: mergeLive = %+v, %v; want emit %v, null %v", tc.name, got, emit, tc.wantEmit, tc.wantNull)
		}
	}
}

func TestIsLiveHostAndReadBounds(t *testing.T) {
	if LiveReadTimeout != 3*time.Second || LiveLines != 60 {
		t.Fatalf("live bounds: timeout=%v lines=%d", LiveReadTimeout, LiveLines)
	}
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{host.Herdr, true},
		{host.HerdrCore, true},
		{host.Orca, true},
		{host.Tmux, true},
		{host.Botmux, false},
		{host.Tern, false},
		{host.Rex, false},
		{"", false},
	} {
		if got := IsLiveHost(tc.kind); got != tc.want {
			t.Errorf("IsLiveHost(%q) = %v, want %v", tc.kind, got, tc.want)
		}
	}
}
