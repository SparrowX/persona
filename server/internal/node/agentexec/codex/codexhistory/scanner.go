package codexhistory

import (
	"os"
	"path/filepath"
	"time"
)

// RolloutScanner holds one Codex home's recent/older directory scan state and
// shared MetaCache. The caller owns locking, snapshot publication and
// list-pass orchestration; this type owns the older-day relist cadence,
// MetaCache pruning and BuildRolloutIndex assembly.
type RolloutScanner struct {
	older   []File
	olderAt time.Time
	metas   *MetaCache
}

// NewRolloutScanner constructs a RolloutScanner backed by metas (or a default
// MetaCache when metas is nil).
func NewRolloutScanner(metas *MetaCache) *RolloutScanner {
	if metas == nil {
		metas = NewMetaCache()
	}
	return &RolloutScanner{metas: metas}
}

// Metas returns the shared MetaCache owned by the scanner.
func (s *RolloutScanner) Metas() *MetaCache {
	return s.metas
}

// ExpireOlder clears the older-day listing timestamp so the next Scan relists
// older day directories and archived_sessions.
func (s *RolloutScanner) ExpireOlder() {
	s.olderAt = time.Time{}
}

// RecentRolloutDirs returns today and each calendar day in window under home.
func RecentRolloutDirs(home string, now time.Time, window time.Duration) []string {
	days := int(window / (24 * time.Hour))
	dirs := make([]string, 0, days+1)
	for d := 0; d <= days; d++ {
		day := now.AddDate(0, 0, -d)
		dirs = append(dirs, filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	}
	return dirs
}

// Scan lists recent rollout files, relists older day directories and
// archived_sessions when olderTTL has elapsed (pruning the shared MetaCache
// to the current listing), and builds the deduped newest-first ScanIndex.
func (s *RolloutScanner) Scan(
	home string,
	now time.Time,
	window, olderTTL, settle time.Duration,
	recentDirs []string,
	recentGlob, olderGlob func(string) ([]string, error),
	idOf func(string) string,
	stale StalePass,
	onBeforeOlder func(),
	onOlderRelist func(all []string, olderDirs map[string]bool),
) ScanIndex {
	files, recent := RecentRolloutFiles(recentDirs, recentGlob, idOf)
	if now.Sub(s.olderAt) > olderTTL {
		if onBeforeOlder != nil {
			onBeforeOlder()
		}
		older, all, olderDirs := OlderRolloutFiles(home, olderGlob, recent, idOf)
		s.older = append(s.older[:0], older...)
		s.olderAt = now
		if onOlderRelist != nil {
			onOlderRelist(all, olderDirs)
		}
		s.pruneMetas(files)
	}
	firstOlder := len(files)
	files = append(files, s.older...)
	return BuildRolloutIndex(
		files, firstOlder, now, window, stale,
		func(path, id string, st os.FileInfo, at time.Time) (Meta, string, bool) {
			return s.metas.Inspect(path, id, st, at, settle)
		},
	)
}

func (s *RolloutScanner) pruneMetas(recent []File) {
	keep := make([]string, 0, len(recent)+len(s.older))
	for _, list := range [][]File{recent, s.older} {
		for _, f := range list {
			keep = append(keep, f.Path)
		}
	}
	s.metas.Prune(keep)
}
