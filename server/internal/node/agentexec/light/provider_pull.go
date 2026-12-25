package light

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// providerPullDeps supplies the node-side secret resolution and catalog lookup used while building pi providers.
type providerPullDeps struct {
	// EnsureManaged pulls the launcher's secrets where they were not yet present.
	EnsureManaged func(ctx context.Context, name string) error
	// ManagedLauncher returns the current managed launcher.
	ManagedLauncher func(name string) (proto.ManagedLauncher, bool)
	// AwayError builds the manager-away refusal for a withheld launcher.
	AwayError func(name string) error
	// PullTimeout bounds each per-launcher secret pull.
	PullTimeout time.Duration
}

// PullProviders resolves every named launcher that exposes a pi API into providers with their secrets. A provider the
// manager refuses (its own-service rule, a key that did not resolve) or cannot be asked for is skipped with why; a
// launcher that left the catalog is dropped silently.
func PullProviders(ctx context.Context, names []string, d ProviderPullDeps) ProvidersAnswer {
	out := ProvidersAnswer{Providers: []Provider{}}
	for _, name := range names {
		pctx, cancel := context.WithTimeout(ctx, d.PullTimeout)
		err := d.EnsureManaged(pctx, name)
		cancel()
		l, ok := d.ManagedLauncher(name)
		switch {
		case err != nil:
			var re *rpc.Error
			if errors.As(err, &re) && re.Message != "" {
				err = errors.New(re.Message)
			}
			out.Skipped = append(out.Skipped, Skipped{Launcher: name, Error: err.Error()})
			continue
		case !ok:
			continue // left the catalog meanwhile
		case l.Withheld:
			out.Skipped = append(out.Skipped, Skipped{Launcher: name, Error: d.AwayError(name).Error()})
			continue
		}
		p, ok := ProviderOf(l)
		if !ok {
			out.Skipped = append(out.Skipped, Skipped{Launcher: name, Error: "no API key for pi to send (it takes no sign-in of its own)"})
			continue
		}
		out.Providers = append(out.Providers, p)
	}
	return out
}
