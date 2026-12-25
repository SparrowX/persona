//go:build !windows

package machinesexec

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestScheduledScriptKeepsArgumentsAndDiagnosticsSeparate(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLLECTOR_TEST_PRIVATE", "hidden")
	t.Setenv("PERSONA_HUB_TOKEN", "secret-token")
	script := proto.ScheduledScript{
		MachineID: "node", Interpreter: "/bin/sh", Directory: dir,
		Args:           []string{"$HOME; echo ignored"},
		Source:         "printf '%s' \"$1$COLLECTOR_TEST_PRIVATE$PERSONA_HUB_TOKEN\"\nprintf diagnostic >&2",
		TimeoutSeconds: 5, Output: proto.ScriptJSON,
	}
	got, err := runScheduledScript(t.Context(), "node", script)
	if err != nil || !got.Completed || got.ExitCode == nil || *got.ExitCode != 0 || !got.HadDiagnostics || string(got.Stdout) != script.Args[0] {
		t.Fatalf("stream or environment isolation failed: got=%+v err=%v", got, err)
	}
	script.Output = proto.ScriptExitOnly
	got, err = runScheduledScript(t.Context(), "node", script)
	if err != nil || !got.Completed || len(got.Stdout) != 0 {
		t.Fatal("exit-only result disclosed output")
	}
	if _, err := runScheduledScript(t.Context(), "other", script); err == nil {
		t.Fatal("accepted a different machine")
	}
	if _, err := runScheduledScript(t.Context(), "", script); err == nil {
		t.Fatal("accepted an unconfigured empty machine")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runScheduledScript(ctx, "node", script); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled launch: %v", err)
	}
}

func TestScheduledScriptNeverDeliversPartialOrFailedOutput(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := proto.ScheduledScript{MachineID: "node", Interpreter: "/bin/sh", Directory: dir, TimeoutSeconds: 5, Output: proto.ScriptJSON}
	s.Source = "printf result; exit 1"
	got, err := runScheduledScript(t.Context(), "node", s)
	if err != nil || got.ExitCode == nil || *got.ExitCode != 1 || len(got.Stdout) != 0 {
		t.Fatal("failed process delivered an artifact")
	}
	s.Source = "printf '%070000d' 0"
	got, err = runScheduledScript(t.Context(), "node", s)
	if err != nil || !got.Overflow || len(got.Stdout) != 0 {
		t.Fatalf("truncated output yielded an artifact: %v", err)
	}
	s.Source = `printf '\377\376'`
	got, err = runScheduledScript(t.Context(), "node", s)
	if err == nil || len(got.Stdout) != 0 {
		t.Fatalf("invalid UTF-8 output accepted: got=%+v err=%v", got, err)
	}
}

func TestRunScheduledScriptStrictParamsAndDirectorySymlink(t *testing.T) {
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"empty":         "",
		"malformed":     "{",
		"unknown_field": `{"machine_id":"node","interpreter":"/bin/sh","source":"true","directory":"` + realDir + `","timeout_seconds":5,"output":"exit_only","extra":1}`,
		"duplicate_key": `{"machine_id":"node","machine_id":"other","interpreter":"/bin/sh","source":"true","directory":"` + realDir + `","timeout_seconds":5,"output":"exit_only"}`,
		"trailing":      `{"machine_id":"node","interpreter":"/bin/sh","source":"true","directory":"` + realDir + `","timeout_seconds":5,"output":"exit_only"} {}`,
	} {
		var re *rpc.Error
		if _, err := RunScheduledScript(t.Context(), json.RawMessage(raw), "node"); !errors.As(err, &re) || re.Code != "invalid_params" {
			t.Errorf("%s: got %v, want invalid_params", name, err)
		}
	}

	linkParent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(linkParent, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(proto.ScheduledScript{
		MachineID: "node", Interpreter: "/bin/sh", Source: "true", Directory: linkDir, TimeoutSeconds: 5, Output: proto.ScriptExitOnly,
	})
	var re *rpc.Error
	if _, err := RunScheduledScript(t.Context(), raw, "node"); !errors.As(err, &re) || re.Code != "invalid_cwd" {
		t.Fatalf("symlink directory: got %v, want invalid_cwd", err)
	}
}

func TestRunScheduledScriptTimeoutAndCancelKillProcessGroup(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("timeout", func(t *testing.T) {
		s := proto.ScheduledScript{
			MachineID: "node", Interpreter: "/bin/sh", Directory: dir,
			Source: "printf partial; sleep 30", TimeoutSeconds: 1, Output: proto.ScriptJSON,
		}
		start := time.Now()
		got, err := runScheduledScript(t.Context(), "node", s)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout got err=%v, want DeadlineExceeded", err)
		}
		if got.Completed || len(got.Stdout) != 0 {
			t.Fatalf("timed out script returned partial result: %+v", got)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("process group kill took too long: %s", elapsed)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		ready := filepath.Join(dir, "cancel-ready")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := proto.ScheduledScript{
			MachineID: "node", Interpreter: "/bin/sh", Directory: dir,
			Source:         "printf partial; touch " + shellQuotePath(ready) + "; sleep 30",
			TimeoutSeconds: 10, Output: proto.ScriptJSON,
		}
		type runResult struct {
			result proto.ScheduledScriptResult
			err    error
		}
		done := make(chan runResult, 1)
		go func() {
			result, err := runScheduledScript(ctx, "node", s)
			done <- runResult{result, err}
		}()
		// Cancel only once the script has started and created its readiness marker.
		waitForReadyFile(t, ready)
		cancel()
		select {
		case got := <-done:
			if !errors.Is(got.err, context.Canceled) {
				t.Fatalf("cancel got %v, want Canceled", got.err)
			}
			if got.result.Completed || len(got.result.Stdout) != 0 {
				t.Fatalf("cancelled script returned partial result: %+v", got.result)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("runScheduledScript did not return after cancellation")
		}
	})
}

// waitForReadyFile polls for a script-created marker without fixed sleeps.
func waitForReadyFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("script never created readiness marker %q", path)
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-t.Context().Done():
			t.Fatalf("test context ended while waiting for %q", path)
		}
	}
}

// shellQuotePath wraps a path in single quotes for the POSIX shell script source.
func shellQuotePath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
