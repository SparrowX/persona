package main

import (
	"bufio"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__sandbox-run" {
		main()
	}
	os.Exit(m.Run())
}

func wrapper(t *testing.T, program string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	return exec.CommandContext(ctx, program, append([]string{"__sandbox-run"}, args...)...)
}

func checkExit(t *testing.T, err error, want int) {
	t.Helper()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != want {
		t.Fatalf("exit = %v, want %d", err, want)
	}
}

// Only the process wrapper and its accept loop belong in this executable.
func TestInitDependencies(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
		cmd.Env = append(os.Environ(), "GOARCH="+arch, "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("list Linux %s dependencies: %v\n%s", arch, err, out)
		}
		const module = "github.com/nwverse/persona/server/"
		for _, dep := range strings.Fields(string(out)) {
			switch dep {
			case module + "cmd/persona-sandbox-init", module + "internal/osproc/sandboxinit", module + "internal/acceptloop":
			default:
				t.Errorf("Linux %s init links unexpected package %s", arch, dep)
			}
		}
	}
}

func TestInitExitAndFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		log  string
	}{
		{[]string{"--oom-score-adj", "0", "--", "sh", "-c", "exit 43"}, 43, ""},
		{[]string{"--oom-score-adj", "1001", "--", "true"}, 2, "invalid oom_score_adj"},
		{[]string{"--resource-check", "128", "50", "invalid", "--", "true"}, 1, "invalid independent resource scope"},
		{[]string{"--unknown", "value"}, 2, "sandbox: unknown --unknown"},
		{[]string{"--proxy-socket", "unused", "--listen", "127.0.0.1:0", "--", "sh", "-c", "kill -KILL $$"}, 137, ""},
		{[]string{"--proxy-socket", "unused", "--listen", "127.0.0.1:0", "--", "/missing/guest"}, 127, "sandbox:"},
	} {
		out, err := wrapper(t, os.Args[0], tc.args...).CombinedOutput()
		checkExit(t, err, tc.code)
		if !strings.Contains(string(out), tc.log) {
			t.Fatalf("diagnostic = %q, want %q", out, tc.log)
		}
	}
}

func startGuest(t *testing.T, program, sock, addr string) *exec.Cmd {
	t.Helper()
	cmd := wrapper(t, program, "--proxy-socket", sock, "--listen", addr, "--", "sh", "-c", `trap 'exit 55' TERM; echo ready; read line`)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("child readiness: %q %v", line, err)
	}
	return cmd
}

func TestInitProxyAndSignal(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "proxy.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reservation.Addr().String()
	reservation.Close()
	cmd := startGuest(t, os.Args[0], sock, addr)
	go func() {
		u, err := ln.Accept()
		if err != nil {
			return
		}
		defer u.Close()
		data, err := io.ReadAll(u)
		if err == nil {
			_, _ = fmt.Fprintf(u, "reply %s", data)
		}
	}()
	client, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err = io.WriteString(client, "sample"); err != nil {
		t.Fatal(err)
	}
	if err = client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(client)
	if err != nil || string(reply) != "reply sample" {
		t.Fatalf("reply = %q, %v", reply, err)
	}
	if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	checkExit(t, cmd.Wait(), 55)
}

// Point this at a release build directory to compare the two real entry points
// with the same idle guest and no extension or manager data.
func TestInitReleaseBinaries(t *testing.T) {
	dir := os.Getenv("PERSONA_TEST_SANDBOX_BIN")
	if dir == "" {
		t.Skip("release binaries not supplied")
	}
	for _, name := range []string{"persona-sandbox-init", "persona-manager"} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if name == "persona-sandbox-init" {
			build, err := buildinfo.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(build.Deps) != 0 {
				t.Fatalf("init must not link external modules: %v", build.Deps)
			}
			out, err := exec.CommandContext(t.Context(), path, "version").Output()
			if err != nil || !strings.HasPrefix(string(out), name+" ") {
				t.Fatalf("release helper check: %q, %v", out, err)
			}
			guest := wrapper(t, path, "--proxy-socket", "unused", "--listen", "127.0.0.1:0", "--", "sh", "-c", "kill -KILL $$")
			checkExit(t, guest.Run(), 137)
		}
		for range 3 {
			cmd := startGuest(t, path, "unused", "127.0.0.1:0")
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
			if err != nil {
				t.Fatal(err)
			}
			_, rss, ok := strings.Cut(string(b), "RssAnon:")
			if !ok {
				t.Fatal("no RssAnon in process status")
			}
			t.Logf("%s size=%d bytes RssAnon=%s", name, info.Size(), strings.TrimSpace(strings.SplitN(rss, "\n", 2)[0]))
			if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			checkExit(t, cmd.Wait(), 55)
		}
	}
}
