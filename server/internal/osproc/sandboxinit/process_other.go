//go:build !linux

package sandboxinit

import (
	"net"

	"github.com/nwverse/persona/server/internal/osproc"
)

func listenProxy(network, address string) (net.Listener, error) {
	return osproc.Listen(network, address)
}

func execTarget(path string, argv, env []string) error { return osproc.Exec(path, argv, env) }
