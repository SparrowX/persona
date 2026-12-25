package knowledge

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// kbStatsYield returns the cooperative yield used by the background stats scans. Each wait defers to foreground
// searches and host pressure and pauses the heavy-disk lock; a scan may spend at most maxYield cumulatively in these
// waits, after which it runs anyway so continuous foreground activity cannot starve it. The scan checks its own
// context first, and cancellation ends the scan even when the yield budget is exhausted.
func (c *Component) kbStatsYield(ctx context.Context, e *kb.Engine, maxYield time.Duration) func(context.Context) error {
	yieldBudget := maxYield
	return func(wctx context.Context) error {
		if err := wctx.Err(); err != nil {
			return err
		}
		if yieldBudget <= 0 {
			return nil
		}
		started := time.Now()
		yctx, cancel := context.WithTimeout(wctx, yieldBudget)
		err := c.waitForKBBackground(yctx, e)
		cancel()
		if wctx.Err() != nil {
			return wctx.Err()
		}
		if elapsed := time.Since(started); elapsed > 0 {
			yieldBudget -= elapsed
		}
		if errors.Is(err, context.DeadlineExceeded) {
			yieldBudget = 0
			return nil
		}
		return err
	}
}
