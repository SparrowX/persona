package recordingext

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

// ownerSettings is whose times, words and evening the texts go by, as the host said last. A host that does not say
// (an older one, or one whose knowledge base is not open yet) leaves what was known.
type ownerSettings struct {
	mu   sync.Mutex
	last summarywriter.Owner
}

func (o *ownerSettings) get() summarywriter.Owner {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.last
}

// readOwner asks the host again: at the start of every background round, so a change shows within two minutes.
func (a *runtimeApp) readOwner(ctx context.Context) {
	if a.policySnapshot == nil {
		return
	}
	snap, err := a.policySnapshot(ctx, "")
	if err != nil {
		return
	}
	said := snap.Owner
	a.owner.mu.Lock()
	defer a.owner.mu.Unlock()
	if zone, err := time.LoadLocation(said.Zone); err == nil && said.Zone != "" {
		a.owner.last.Zone = zone
	}
	a.owner.last.Name = cmp.Or(said.Name, a.owner.last.Name)
	a.owner.last.Language = cmp.Or(said.Language, a.owner.last.Language)
	a.owner.last.Evening = cmp.Or(said.Evening, a.owner.last.Evening)
}
