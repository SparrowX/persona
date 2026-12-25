package desktop

// This file holds the remaining pure launcher-routing core of the Claude
// Desktop new-session path (W11-C1). The node kernel owns the live set of
// explicit shell launchers (launcher cache), the user-facing refusal sentinel
// and the Codex App family; the rules below are the no-I/O decisions those
// adapters call.

// IsLauncher reports whether name is the desktop app's own launcher rather
// than a login-shell launcher that happens to share the name. shellLaunchers
// is the node kernel's explicit shell-launcher set, read live so test
// redirects (shellLaunchers(t, ...)) keep deciding correctly.
func IsLauncher(name string, shellLaunchers map[string]bool) bool {
	return name == DesktopLauncherName && !shellLaunchers[name]
}

// TerminalLauncher resolves what a terminal start runs for the desktop
// launcher. handled is false when launcher is not the desktop app's, so the
// node adapter can apply its other app families (codex-app) and finally fall
// back to the launcher name itself. refuseNew is true for a new start (resume
// empty), which the node adapter reports with its own user-facing refusal; a
// resume of an existing session runs plain claude.
func TerminalLauncher(launcher, resume string, shellLaunchers map[string]bool) (command string, refuseNew bool, handled bool) {
	if !IsLauncher(launcher, shellLaunchers) {
		return "", false, false
	}
	if resume == "" {
		return "", true, true
	}
	return "claude", false, true
}
