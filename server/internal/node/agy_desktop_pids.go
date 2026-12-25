package node

import (
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

// agyDesktopHubPIDsOf is swapped by unit tests to inject deterministic desktop host PIDs without touching disk.
var agyDesktopHubPIDsOf = readAgyDesktopHubPIDs

func (n *Node) agyDesktopHostPIDs() []int {
	if n == nil || agyDesktopHubPIDsOf == nil {
		return nil
	}
	if n.home == "" && strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")) == "" {
		return nil
	}
	return agyDesktopHubPIDsOf(n.home)
}

func agyDesktopFileOwnedByCurrentUser(info os.FileInfo) bool {
	return agy.DesktopFileOwnedByCurrentUser(info)
}

func readAgyDesktopHubPIDs(home string) []int {
	return agy.ReadDesktopHubPIDs(home, agyDesktopHubAlive)
}
