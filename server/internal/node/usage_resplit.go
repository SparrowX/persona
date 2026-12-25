package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/proto"
)

// Directory re-split orchestration stays in the node root because it drives
// the manager RPC and the connection-scoped DirBook; the pure request/planning
// rules live in usageledger.

// resplitUsage asks the manager for the week's re-split passes.
func (n *Node) resplitUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(usageledger.ResplitDelay):
	}
	dirs := n.usageDirs.get()
	if n.peer == nil || dirs == nil {
		return
	}
	for range usageledger.ResplitPasses {
		if !n.resplitPass(ctx, dirs) {
			return
		}
	}
}

// resplitPass runs one manager-named pass.
func (n *Node) resplitPass(ctx context.Context, dirs *usageledger.DirBook) bool {
	var st usageledger.ResplitStatus
	ask := map[string]any{}
	if dirs.Temps {
		ask["temp_dirs"] = true
	}
	cctx, cancel := context.WithTimeout(ctx, usageledger.BackfillCall)
	err := n.peer.Call(cctx, "usage.resplit.status", ask, &st)
	cancel()
	if err != nil || st.Done || st.Since >= st.Before {
		return false
	}
	if st.Pass != "" && (st.Pass != usageledger.ResplitPassTemp || !dirs.Temps) {
		return false
	}
	since, before := time.Unix(st.Since, 0), time.Unix(st.Before, 0)
	started := time.Now()
	lim := &usageledger.Limiter{Rate: usageledger.BackfillRate, Start: started}
	files := usageledger.MeteredFiles(n.backfillFiles(ctx, since, lim))
	queries := usageledger.MeteredQueries(n.usageQueries())
	buckets, err := n.usageScanHorizon(ctx, files, queries, since, before, before, lim, int64(usageledger.ResplitStep/time.Second))
	if err != nil {
		return false
	}
	if st.Pass == usageledger.ResplitPassTemp {
		buckets = usageledger.FilterTemp(buckets, n.home)
	}
	resolved := map[string]*proto.UsageDir{}
	moved := 0
	for _, req := range usageledger.ResplitRequests(buckets, before) {
		if dirs := usageledger.BackfillDirs(ctx, n.home, req.Buckets, resolved); len(dirs) > 0 {
			req.Dirs = dirs
		}
		if st.Pass != "" {
			req.Pass = st.Pass
		}
		var res struct {
			Moved int `json:"moved"`
		}
		cctx, cancel := context.WithTimeout(ctx, usageledger.BackfillCall)
		err := n.peer.Call(cctx, "usage.resplit", req, &res)
		cancel()
		if err != nil {
			n.logger.Printf("usage re-split%s: %v (%d split)", usageledger.Label(st.Pass), err, moved)
			return false
		}
		moved += res.Moved
	}
	n.logger.Printf("usage re-split%s: %d buckets read in %s, %d split", usageledger.Label(st.Pass), len(buckets), time.Since(started).Round(time.Second), moved)
	return true
}
