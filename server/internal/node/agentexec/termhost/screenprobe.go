package termhost

import (
	"context"
	"io"
	"net"
	"strconv"
	"time"
)

// ScreenSharingPort is where macOS's Screen Sharing (VNC) listens; the live screen reaches it through the hub's
// port relay and desktop.status starts its default VNC scan there.
const ScreenSharingPort = 5900

// ScreenSharing reports whether macOS's Screen Sharing answers on 127.0.0.1:ScreenSharingPort.
func ScreenSharing(ctx context.Context) bool {
	return answersRFB(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(ScreenSharingPort)))
}

// answersRFB reports whether what listens at addr greets with RFB's version ("RFB 003.889" from macOS Screen
// Sharing). It is a pure local TCP probe with a bounded dial/read deadline.
func answersRFB(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	greeting := make([]byte, 4)
	_, err = io.ReadFull(c, greeting)
	return err == nil && string(greeting) == "RFB "
}
