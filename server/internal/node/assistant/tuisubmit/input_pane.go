package tuisubmit

import (
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// InputPane identifies the process that owns the input queue.
type InputPane struct {
	pid   int
	start string
	boot  string
}

var inputBootID = sync.OnceValue(func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	id, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(id))
})

// CaptureInputPane snapshots the identity as soon as the bridge has a pane.
func CaptureInputPane(pid int) InputPane {
	return InputPane{pid: pid, start: procinfo.StartMark(pid), boot: inputBootID()}
}
