package desktop

// SeedArgv builds the headless Claude Code arguments that seed a desktop
// transcript: a non-interactive print run pinned to session id, renaming the
// session to title (the folder-derived name the app sidebar shows). prefix is
// the platform program prefix returned by the node executable adapter (nil on
// POSIX, the bundled node+cli.js pair for a Windows claude.cmd). The append
// keeps the caller's prefix backing-array behavior exactly as the node seed
// closure used it.
func SeedArgv(prefix []string, id, title string) []string {
	return append(prefix, "-p", "--session-id", id, "/rename "+title)
}
