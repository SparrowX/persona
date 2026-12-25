package desktop

import "time"

// DefaultDirs reports the platform default desktop data directories for home.
func DefaultDirs(home string) []string { return claudeDesktopDirs(home) }

// OverrideDirsForTest replaces the desktop data-directory resolver for tests and returns a restore function.
func OverrideDirsForTest(fn func(home string) []string) func() {
	old := claudeDesktopDirs
	claudeDesktopDirs = fn
	return func() { claudeDesktopDirs = old }
}

// OpensOnThisPlatform reports whether the desktop app can open links here.
func OpensOnThisPlatform() bool { return claudeDesktopOpens }

// ReadIndex builds the catalog index for the desktop app's data under home.
func ReadIndex(home string) ClaudeDesktopIndex { return ReadIndexDirs(claudeDesktopDirs(home)) }

// MaxOffline bounds the top-level desktop sessions the offline list shows.
const MaxOffline = maxDesktopOffline

// MaxFolded bounds the sessions folded under another row.
const MaxFolded = maxDesktopFolded

// HasRetainedAssociation reports whether the process-local deleted-entry cache
// still retains a tombstone association for marker.
func HasRetainedAssociation(marker string) bool {
	claudeDesktopFiles.Lock()
	defer claudeDesktopFiles.Unlock()
	_, ok := claudeDesktopFiles.Associations[marker]
	return ok
}

const shownTogether = 5 * time.Second

// Shown reports whether id is among the sessions the app shows now.
func (x ClaudeDesktopIndex) Shown(id string) bool {
	e, ok := x.Seen[id]
	return ok && e.Focused > 0 && e.Focused >= x.LastShown-shownTogether.Milliseconds()
}
