package rolepipeline

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// HydrateHost exposes the manager's pipeline cache and timer arming to the list hydration pass.
type HydrateHost interface {
	Cached(todoID string) *assistantwire.RolePipeline
	LoadMissing(ctx context.Context, ids []string) map[string]*assistantwire.RolePipeline
	ScheduleTimeout(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
}

// Hydrate loads the pipeline documents for ids from the cache and at most one batch store read, arming each missing
// document's timers as it lands. Arming may synchronously settle an overdue timer; the settled copy is re-read from
// the cache before projection so the caller never projects the stale pre-settlement state.
func Hydrate(ctx context.Context, host HydrateHost, ids []string) map[string]*assistantwire.RolePipeline {
	loaded := map[string]*assistantwire.RolePipeline{}
	var missing []string
	for _, id := range ids {
		if p := host.Cached(id); p != nil {
			loaded[id] = p
		} else {
			missing = append(missing, id)
		}
	}
	for id, p := range host.LoadMissing(ctx, missing) {
		loaded[id] = p
		host.ScheduleTimeout(ctx, id, p)
		if cur := host.Cached(id); cur != nil {
			loaded[id] = cur
		}
	}
	return loaded
}
