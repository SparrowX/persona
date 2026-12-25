//go:build !windows

package codexstart

import (
	"os"
	"runtime"
)

// BundledAppCLI finds the native CLI bundled with the ChatGPT desktop app on macOS.
func BundledAppCLI() string {
	if runtime.GOOS == "darwin" {
		path := "/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex"
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}
