package node

import (
	"context"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// Keep aliases for node callers outside the usage ledger.
const (
	usageWindow  = usageledger.Window
	usageMaxLine = usageledger.MaxLine
)

type usageMeter = usageledger.Meter

func newUsageMeter() *usageMeter { return usageledger.NewLiveMeter() }

// usageReportMap renders the typed leaf report as the historical "usage"
// notification map. It keeps white-box tests and the wire payload identical.
func usageReportMap(m *usageledger.Meter, now time.Time) (map[string]any, bool) {
	rep, ok := m.Report(now)
	if !ok {
		return nil, false
	}
	params := map[string]any{
		"buckets":   rep.Buckets,
		"full":      rep.Full,
		"launchers": rep.Launchers,
	}
	if len(rep.Dirs) > 0 {
		params["dirs"] = rep.Dirs
	}
	return params, true
}

func eachLine(r io.Reader, fn func([]byte)) int64 {
	return codexlivetools.ScanLines(r, func(line []byte, _, _ int64) bool { fn(line); return true })
}

// usageFiles lists the files that may hold usage of the window, every adapter's.
func (n *Node) usageFiles(cutoff time.Time) []usageledger.Path {
	var out []usageledger.Path
	for _, ad := range n.usageAdapters() {
		for _, p := range ad.Paths(cutoff) {
			if st, err := os.Stat(p); err == nil && st.ModTime().After(cutoff) && n.scopedTranscriptAllows(p) {
				out = append(out, usageledger.Path{Path: p, Stat: st, Source: ad})
			}
		}
	}
	return out
}

// meterUsage scans every usageledger.Every and reports what changed.
func (n *Node) meterUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	if ctx.Err() != nil {
		return
	}
	m := usageledger.NewLiveMeter()
	m.LauncherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	if keeps, temps, sessions := n.usageKeepsDirs(ctx); keeps {
		dirs := usageledger.NewDirBook(n.home)
		dirs.Temps, dirs.Sessions = temps, sessions
		m.Sessions = sessions
		if sessions && n.codices != nil {
			m.LegacyCodex = n.legacyCodexHome()
		}
		go dirs.Run(ctx)
		n.usageDirs.p.Store(dirs)
		defer n.usageDirs.p.CompareAndSwap(dirs, nil)
		n.meterDirs(m, dirs)
	}
	queries := n.usageQueries()
	qenv := opencodeNodeEnv{n: n}
	t := time.NewTicker(usageledger.LiveEvery)
	defer t.Stop()
	var lastUsage time.Time
	for {
		now := time.Now()
		cutoff := now.Add(-usageledger.Window)
		for _, f := range n.usageFiles(cutoff) {
			if ctx.Err() != nil {
				return
			}
			m.Scan(f, cutoff)
		}
		for _, q := range queries {
			for _, r := range q.Poll(ctx, qenv, cutoff) {
				m.Add(&usageledger.File{Dir: m.DirOfRecord(q, r.Session)}, r, cutoff)
			}
		}
		m.Prune(cutoff)
		n.flushRuntimeUsage()
		if n.peer != nil {
			if now.Sub(lastUsage) >= usageledger.Every { // the minute-bucket report keeps its 10s cadence
				lastUsage = now
				if params, ok := usageReportMap(m, now); ok {
					params["load"], params["cpus"] = sysmon.LoadAverage(), runtime.NumCPU()
					_ = n.peer.Notify("usage", params)
				}
			}
			if fr := m.LiveFrameFromRuntime(now, &n.usage.reports); fr != nil { // runtime reports share the ring; five-second frame, quiet when idle; a fresh Serve's first frame is Full
				_ = n.peer.Notify(proto.EventLiveRate, fr)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
