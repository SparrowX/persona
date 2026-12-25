package desktop

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type stubOpenPort struct {
	scoped       bool
	opensEnabled bool
	t            *testing.T
}

func (p stubOpenPort) Scoped() bool       { return p.scoped }
func (p stubOpenPort) OpensEnabled() bool { return p.opensEnabled }
func (p stubOpenPort) Index() ClaudeDesktopIndex {
	p.t.Fatal("scoped or disabled open flow must never inspect desktop index")
	return ClaudeDesktopIndex{}
}
func (p stubOpenPort) StateAvailable() bool {
	p.t.Fatal("scoped or disabled open flow must never inspect node state")
	return false
}
func (p stubOpenPort) StateLoaded(context.Context) error          { return nil }
func (p stubOpenPort) StateGet(string) (DesktopNewState, bool)    { return DesktopNewState{}, false }
func (p stubOpenPort) Clock() DesktopClock                        { return DesktopRealClock{} }
func (p stubOpenPort) OpenTimeout() time.Duration                 { return time.Second }
func (p stubOpenPort) InboxGrace() time.Duration                  { return time.Second }
func (p stubOpenPort) OwnerDelivery(context.Context) bool         { return false }
func (p stubOpenPort) SafeSlash(string) bool                      { return false }
func (p stubOpenPort) EnsureImport(context.Context, string) error { return nil }
func (p stubOpenPort) OpenLink(context.Context, string) error {
	p.t.Fatal("scoped or disabled open flow must never open desktop link")
	return nil
}
func (p stubOpenPort) ProbeOutside(string) DesktopOpenProbe { return DesktopOpenProbe{} }
func (p stubOpenPort) TransferSettings(string, string)      {}
func (p stubOpenPort) SendOutside(context.Context, string, string, []proto.Image) (bool, error) {
	return false, nil
}
func (p stubOpenPort) OutsideExists(string) bool         { return false }
func (p stubOpenPort) OpenElsewhereRefusal(string) error { return nil }
func (p stubOpenPort) PeerCommandRefusal() error         { return nil }
func (p stubOpenPort) OpenTimeoutRefusal() error         { return nil }
func (p stubOpenPort) PeerUnreachableRefusal() error     { return nil }
func (p stubOpenPort) PeerUnsupportedRefusal() error     { return nil }
func (p stubOpenPort) Logf(string, ...any)               {}

func TestDesktopOpenFlowScopedOrDisabledNeverInspectsOrOpens(t *testing.T) {
	for _, tc := range []struct {
		name         string
		scoped       bool
		opensEnabled bool
	}{
		{name: "scoped", scoped: true, opensEnabled: true},
		{name: "opens disabled", scoped: false, opensEnabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := NewDesktopOpenFlow(stubOpenPort{scoped: tc.scoped, opensEnabled: tc.opensEnabled, t: t})
			handled, err := flow.SendThrough(context.Background(), "aaaaaaaa-0000-4000-8000-000000000001", "continue", nil)
			if handled || err != nil {
				t.Fatalf("SendThrough = (%v, %v), want (false, nil)", handled, err)
			}
		})
	}
}

func TestDesktopOpenTranscript(t *testing.T) {
	const (
		local   = "local_aaaaaaaa-0000-4000-8000-000000000001"
		initial = "aaaaaaaa-0000-4000-8000-000000000001"
		moved   = "aaaaaaaa-0000-4000-8000-000000000002"
	)
	idx := ClaudeDesktopIndex{
		About: map[string]ClaudeDesktopAbout{
			moved: {Local: local},
		},
	}
	if got := desktopOpenTranscript(idx, local, initial); got != moved {
		t.Fatalf("desktopOpenTranscript = %q, want %q", got, moved)
	}
	if got := desktopOpenTranscript(ClaudeDesktopIndex{}, local, initial); got != initial {
		t.Fatalf("desktopOpenTranscript fallback = %q, want %q", got, initial)
	}
}
