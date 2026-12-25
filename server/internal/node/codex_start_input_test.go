//go:build !node_shard || node_codex

package node

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Even if an older CLI displays an update offer, native-argv startup only
// skips the offer. It never pastes or presses Enter to deliver the prompt.
func TestCodexNativeStartupSkipsUpdateAndConfirmsCompletePrompt(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			n, f := stalledCodexNode(t)
			withCodexWaits(t)
			codexStartWait = time.Second
			home := filepath.Dir(n.dir)
			cwd := filepath.Join(home, "proj")
			prompt := "Context 中文 🧪\n\nAll lines, quotes \" and $HOME stay literal.\nFinal line."
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
					f.setScreen("w1:p2", cxUpdate0169)
				}
				if isKeys("escape")(c) {
					first := prompt
					if partial {
						first = "Context 中文"
					}
					writeWaitRollout(t, home, cwd, startThread, time.Now(), first)
					f.setScreen("w1:p2", cxReady)
				}
			})
			session, err := n.startCodex(context.Background(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{}, prompt, "w1", "", "")
			if partial {
				if err == nil || len(f.trace("tab.close", "pane.close")) == 0 {
					t.Fatalf("partial first message succeeded or left its pane: %+v %v", session, err)
				}
			} else if err != nil || session.SessionID != startThread {
				t.Fatalf("native start not confirmed: %+v %v", session, err)
			}
			if len(f.trace("pane.send_text", "agent.prompt")) != 0 {
				t.Fatal("native first prompt went through terminal input")
			}
			for _, c := range f.calls() {
				if c.Method == "pane.send_keys" && !isKeys("escape")(c) {
					t.Fatalf("startup sent %v instead of Escape", keysOf(c))
				}
			}
		})
	}
}
