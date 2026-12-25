package peer

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
)

func testInboxPipeSuffix() string {
	return fmt.Sprintf("p%d-%s", os.Getpid(), strconv.FormatInt(time.Now().UnixNano()%1e9, 36))
}

func TestClaudeDesktopInboxProbeDoesNotConnectWindows(t *testing.T) {
	name := `\\.\pipe\LOCAL\cc-msg-test-` + testInboxPipeSuffix()
	if InboxExists(name) {
		t.Fatal("absent inbox was found")
	}
	listener, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan bool, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			conn.Close()
			accepted <- true
		}
	}()
	if !InboxExists(name) {
		t.Fatal("listening inbox was not found")
	}
	select {
	case <-accepted:
		t.Fatal("the existence check connected to the inbox")
	case <-time.After(100 * time.Millisecond):
	}
}
