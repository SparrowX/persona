package cursor

import (
	"os"
	"path/filepath"
	"strings"
)

// ACPEnabled reports whether the Cursor ACP bridge is allowed for a node data directory. The PERSONA_CURSOR_ACP
// override wins (explicit off values disable it); otherwise a cursor-acp.off marker file in the node dir disables it.
// The bridge defaults to enabled when neither override is present.
func ACPEnabled(dir string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PERSONA_CURSOR_ACP"))) {
	case "0", "false", "no", "off":
		return false
	}
	if dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "cursor-acp.off")); err == nil {
			return false
		}
	}
	return true
}
