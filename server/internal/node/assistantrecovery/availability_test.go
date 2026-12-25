package assistantrecovery

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A local launcher's script picks its gateway, so the one model its registration names does not list what it can run:
// a saved model of another name is kept, as on the computer's own launcher.
func TestPersistedModelOfALocalLauncherIsNotLimitedToTheRegisteredOne(t *testing.T) {
	for _, local := range []bool{true, false} {
		l := proto.ManagedLauncher{Name: "mycc", Agent: "claude", Model: "vendor-a", Local: local}
		got := PersistedModelAvailable(t.Context(), l.Name, "vendor-b", false,
			func(string) (proto.ManagedLauncher, bool) { return l, true },
			func(_ context.Context, _, model string) (string, error) { return model, nil },
			func(string, string) (proto.LauncherModels, bool) { return proto.LauncherModels{}, false },
			func(l proto.ManagedLauncher) map[string]bool { return map[string]bool{l.Model: true} })
		if got != local {
			t.Fatalf("local=%v: available %v", local, got)
		}
	}
}
