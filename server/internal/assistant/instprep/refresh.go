package instprep

import (
	"context"
	"sync"
	"time"
)

// refreshTimeout bounds one directory's preparation.
const refreshTimeout = 30 * time.Second

// Refresh prepares the directories of each computer in targets (its id to the spaces kept current there, "" the
// assistant's own) that changed since the manager last prepared them. A computer that is not online is skipped, and the
// next round tries it again. Every computer has its own goroutine, so one that is slow or fails holds back no other;
// Refresh returns once all are done.
func Refresh(ctx context.Context, targets map[string][]string, online func(ctx context.Context, machine string) bool,
	prepare func(ctx context.Context, machine, space string, onlyChanged bool) (string, bool, error), logf func(string, ...any)) {
	var wg sync.WaitGroup
	for machine, spaces := range targets {
		if !online(ctx, machine) {
			continue
		}
		wg.Go(func() {
			for _, space := range spaces {
				cctx, cancel := context.WithTimeout(ctx, refreshTimeout)
				_, wrote, err := prepare(cctx, machine, space, true)
				cancel()
				switch {
				case err != nil:
					logf("assistant: refresh instructions (space %q) on %s: %v", space, machine, err)
				case wrote:
					logf("assistant: wrote the CLAUDE.md of space %q on %s", space, machine)
				}
			}
		})
	}
	wg.Wait()
}
