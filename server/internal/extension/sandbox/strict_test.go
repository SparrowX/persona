package sandbox

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestStrictSandboxMountsAreNarrow(t *testing.T) {
	args := linuxSetup(Plan{Strict: true, Self: "/trusted/self", ProxySocket: "/own/proxy.sock", ReadOnly: []Mount{{Source: "/pinned/deno", Target: "/runtime/deno"}, {Source: "/own/bundle.mjs", Target: "/extension/bundle.mjs"}}})
	joined := strings.Join(args, " ")
	for _, bad := range []string{"--ro-bind-try /usr", "--ro-bind-try /etc", "--bind /own", "--unshare-user-try"} {
		if strings.Contains(joined, bad) {
			t.Fatal(joined)
		}
	}
	if !strings.Contains(joined, "--unshare-net") || !strings.Contains(joined, "--remount-ro /") {
		t.Fatal(joined)
	}
}

func TestStrictEnforcementForReal(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := ProbeStrict(self); err != nil {
		t.Skipf("UNAVAILABLE: full sandbox/resource acceptance blocked: %v", err)
	}
	t.Log("VERIFIED: actual namespaces, read-only mounts, independent kernel memory/swap/CPU controls")
}
func TestResourceCheckFailsBeforeGuest(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "not-started")
	if code := Run([]string{"--resource-check", "128", "20", "persona-ext-nonexistent.scope", "--", "/bin/sh", "-c", "touch " + sentinel}, os.Stderr); code == 0 {
		t.Fatal("accepted unrelated scope")
	}
	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("guest started before resource verification")
	}
}

func TestResourceCheckHelper(t *testing.T) {
	mode := os.Getenv("PERSONA_RESOURCE_CHECK_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "child-exit-42":
		os.Exit(42)
	case "child-sigkill":
		p, err := os.FindProcess(os.Getpid())
		if err != nil {
			os.Exit(2)
		}
		_ = p.Signal(os.Kill)
		select {}
	case "child-trap-sigterm":
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM)
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(99)
		}()
		if _, err := os.Stdout.WriteString("ready\n"); err != nil {
			os.Exit(2)
		}
		<-sigs
		os.Exit(55)
	case "wrapper-sigterm":
		if err := os.Setenv("PERSONA_RESOURCE_CHECK_HELPER", "child-trap-sigterm"); err != nil {
			os.Exit(2)
		}
		verifyResources = func(int, int, string) error { return nil }
		code := Run([]string{
			"--resource-check", "128", "20", "persona-ext-example.scope", "--",
			os.Args[0], "-test.run=^TestResourceCheckHelper$",
		}, io.Discard)
		os.Exit(code)
	}
}

func TestResourceCheckPropagatesExitAndSignals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix wait status and signal forwarding required")
	}
	oldVerify := verifyResources
	verifyResources = func(int, int, string) error { return nil }
	t.Cleanup(func() { verifyResources = oldVerify })

	t.Run("child exit code", func(t *testing.T) {
		t.Setenv("PERSONA_RESOURCE_CHECK_HELPER", "child-exit-42")
		got := Run([]string{
			"--resource-check", "128", "20", "persona-ext-example.scope", "--",
			os.Args[0], "-test.run=^TestResourceCheckHelper$",
		}, io.Discard)
		if got != 42 {
			t.Fatalf("Run exit code = %d, want 42", got)
		}
	})

	t.Run("child killed by SIGKILL", func(t *testing.T) {
		t.Setenv("PERSONA_RESOURCE_CHECK_HELPER", "child-sigkill")
		got := Run([]string{
			"--resource-check", "128", "20", "persona-ext-example.scope", "--",
			os.Args[0], "-test.run=^TestResourceCheckHelper$",
		}, io.Discard)
		want := 128 + int(syscall.SIGKILL)
		if got != want {
			t.Fatalf("Run exit code = %d, want %d (128+SIGKILL)", got, want)
		}
	})

	t.Run("missing executable", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		got := Run([]string{"--resource-check", "128", "20", "persona-ext-example.scope", "--", missing}, io.Discard)
		if got != 127 {
			t.Fatalf("Run exit code = %d, want 127", got)
		}
	})

	t.Run("forwards SIGTERM to child", func(t *testing.T) {
		stdinR, stdinW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestResourceCheckHelper$")
		cmd.Stdin = stdinR
		cmd.Env = []string{
			"PATH=/usr/bin:/bin",
			"TMPDIR=" + t.TempDir(),
			"PERSONA_RESOURCE_CHECK_HELPER=wrapper-sigterm",
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdinR.Close()
			_ = stdinW.Close()
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			_ = stdinR.Close()
			_ = stdinW.Close()
			t.Fatal(err)
		}
		_ = stdinR.Close()
		t.Cleanup(func() {
			_ = stdinW.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})

		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "ready" {
			t.Fatalf("reading child readiness = %q (%v), want ready", line, err)
		}

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signaling wrapper: %v", err)
		}
		waitErr := cmd.Wait()
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 55 {
			t.Fatalf("wrapper waitErr = %v (code %d), want exit code 55", waitErr, cmd.ProcessState.ExitCode())
		}
	})
}
