//go:build !linux && !darwin && !windows

package peer

import (
	"errors"
	"net"
)

// errPeerUnknown is returned where the platform cannot name the process at the
// other end of a socket.
var errPeerUnknown = errors.New("the process at the other end of a socket is not known on this system")

// SocketPeerPID: not known here, so the plugin bridge hands nothing to anyone.
func SocketPeerPID(net.Conn) (int, error) { return 0, errPeerUnknown }
