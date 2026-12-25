package sandboxinit

import (
	"net"
	"syscall"
)

// Linux accept4 sets SOCK_CLOEXEC atomically, as in osproc/accept_other.go.
// Keep the Linux init free of the manager's process inspection dependencies.
func listenProxy(network, address string) (net.Listener, error) { return net.Listen(network, address) }

func execTarget(path string, argv, env []string) error { return syscall.Exec(path, argv, env) }
