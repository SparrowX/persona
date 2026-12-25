// Wave 12-3b Codex app-server stderr watcher. The process struct and its
// mutex stay in the node root; this package owns line scanning, ANSI cleanup,
// the bounded tail and error logging through the narrow CodexStderrProc port.
package assistant

import (
	"io"
	"log"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
)

// CodexStderrProc is the stderr-tail surface a Codex assistant process exposes.
type CodexStderrProc interface {
	CloseStderrDone()
	SetStderrTail([]string)
	TailLimit() int
	StripANSI(string) string
	RedactSecrets(string) string
}

// WatchCodexStderr keeps the last sanitized lines an app-server printed on
// stderr (what a failed start said) and logs its ERROR lines, until stderr
// ends. It closes the process's stderr-done channel on return.
func WatchCodexStderr(d CodexStderrProc, logger *log.Logger, agent, key string, stderr io.Reader) {
	defer d.CloseStderrDone()
	var tail []string
	light.LogLines(stderr, func(l string) {
		if strings.Contains(l, "ERROR") && !strings.Contains(l, "unrecognized configuration") {
			logger.Printf("assistant %s %s: %s", agent, key, d.RedactSecrets(l))
		}
		if clean := strings.TrimSpace(d.StripANSI(l)); clean != "" {
			if tail = append(tail, clean); len(tail) > d.TailLimit() {
				tail = tail[1:]
			}
			d.SetStderrTail(append([]string(nil), tail...))
		}
	})
}
