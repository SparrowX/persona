package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestResourceCLICallsUseVerifiedProcessSession(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix peer credentials")
	}
	n, hub := runtimeNode(t)
	n.mu.Lock()
	n.procs["verified-session"] = &assistantProc{id: "verified-session", cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}
	n.panes = map[string]string{"w1:p1": "another-session"}
	n.mu.Unlock()
	ask := mcpRelay(t, n, hub)
	for _, name := range []string{"resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool} {
		got := ask(map[string]any{"kind": "cli.call", "name": name, "args": map[string]any{}, "pane": "w1:p1", "session_id": "forged"})
		if assistantwire.IsResourceLaneTool(name) && got["verified_lane_caller"] != true {
			t.Fatalf("%s missing attestation: %v", name, got)
		}
		if got["name"] != name || got["session_id"] != "verified-session" || got["assistant"] != true {
			t.Fatalf("%s did not use process identity: %v", name, got)
		}
	}
}

// Use a real child and OS birth mark. Only the parent session registry and
// its Codex environment are fixtures, so a sibling session cannot borrow it.
func TestResourceLaneProcessOwnershipAndExit(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix process identity")
	}
	const thread = "01a22c63-1111-7111-8111-111111111111"
	n, hub := runtimeNode(t)
	n.codices = newCodexRegistry()
	n.codices.threads["caller"] = codexSource{thread: thread}
	original := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = original })
	paneEnvOfPID = func(pid int) map[string]string {
		if pid == os.Getpid() {
			return map[string]string{"CODEX_THREAD_ID": thread}
		}
		return nil
	}
	ask, refused := mcpRelayChecked(t, n, hub)
	for _, kind := range []string{"cli.call", "mcp.call"} {
		params := map[string]any{"kind": kind, "name": assistantwire.ResourceLaneTool, "args": map[string]any{"action": "take", "lane": "fulltest@box"}}
		got := ask(params)
		if got["session_id"] != "caller" || got["verified_lane_caller"] != true || got["assistant"] != false {
			t.Fatalf("missing Agent attestation on %s: %v", kind, got)
		}
		params["session_id"] = "foreign"
		refused(params)
	}
	child := exec.CommandContext(t.Context(), "cat")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = stdin.Close()
			_ = child.Wait()
		}
	})
	probe := func(session, start string) (any, error) {
		params, _ := json.Marshal(map[string]any{"session_id": session, "pid": child.Process.Pid, "start": start})
		return n.resourceProcess(t.Context(), params)
	}
	if _, err := probe("other", ""); err == nil {
		t.Fatal("bound another session's process")
	}
	bound, err := probe("caller", "")
	if err != nil {
		t.Fatal(err)
	}
	start := bound.(map[string]string)["start"]
	if start == "" || start != procStartMark(child.Process.Pid) {
		t.Fatalf("process mark: %q", start)
	}
	if live, err := probe("caller", start); err != nil || live.(map[string]string)["start"] != start {
		t.Fatalf("live child: %v %v", live, err)
	}
	if reused, err := probe("caller", "old-mark"); err != nil || !reused.(map[string]bool)["gone"] {
		t.Fatalf("pid reuse: %v %v", reused, err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if exited, err := probe("caller", start); err != nil || !exited.(map[string]bool)["gone"] {
		t.Fatalf("exited child: %v %v", exited, err)
	}
}
