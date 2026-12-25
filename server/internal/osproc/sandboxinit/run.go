// Package sandboxinit implements the Linux sandbox's first process. Keep its
// Linux build independent of server startup and third-party dependencies.
//
//persona:layer application
package sandboxinit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"

	"github.com/nwverse/persona/server/internal/acceptloop"
)

const RunCommand = "__sandbox-run"
const ValidationRunCommand = "__source-validator-run"
const SelfPath = "/run/persona/personad"

// Run is RunCommand: carry the sandbox's loopback port to the proxy's socket, run the program with this process's
// stdin, stdout and stderr, pass on the signals the hub sends, and exit as it does.
func Run(args []string, stderr io.Writer, verifyResources func(int, int, string) error) int {
	if len(args) > 0 && args[0] == "--oom-score-adj" {
		return runOOMScoreAdjExec(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "--development-exec" {
		return RunDevelopmentExec(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "--resource-check" {
		if len(args) < 6 || args[4] != "--" {
			return 2
		}
		memory, mErr := strconv.Atoi(args[1])
		cpu, cErr := strconv.Atoi(args[2])
		if mErr != nil || cErr != nil {
			return 2
		}
		if err := verifyResources(memory, cpu, args[3]); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return runSupervised(args[5], args[6:], stderr, stderr)
	}
	var sock, listen string
	var dev []string
	for len(args) > 0 && args[0] != "--" {
		if args[0] == "--development-limits" {
			if !DevelopmentResourcesBuilt || len(args) < 4 {
				return 2
			}
			dev, args = args[1:4], args[4:]
			continue
		}
		if len(args) < 2 {
			fmt.Fprintln(stderr, "sandbox: --proxy-socket <path> --listen <addr> -- <command> …")
			return 2
		}
		switch args[0] {
		case "--proxy-socket":
			sock = args[1]
		case "--listen":
			listen = args[1]
		default:
			fmt.Fprintf(stderr, "sandbox: unknown %s\n", args[0])
			return 2
		}
		args = args[2:]
	}
	if len(args) < 2 || sock == "" || listen == "" {
		fmt.Fprintln(stderr, "sandbox: --proxy-socket <path> --listen <addr> -- <command> …")
		return 2
	}
	ln, err := listenProxy("tcp", listen)
	if err != nil {
		fmt.Fprintf(stderr, "sandbox: %v\n", err)
		return 1
	}
	defer ln.Close()
	go carry(ln, sock, stderr)
	if dev != nil {
		return runDevelopmentChild(append(dev, args...), SelfPath, stderr)
	}
	return runSupervised(args[1], args[2:], os.Stderr, stderr)
}

func runSupervised(name string, args []string, childStderr, errOut io.Writer) int {
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, childStderr
	if err := cmd.Start(); err != nil {
		signal.Stop(sigs)
		fmt.Fprintf(errOut, "sandbox: %v\n", err)
		return 127
	}
	proc := cmd.Process
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case s := <-sigs:
				_ = proc.Signal(s)
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	signal.Stop(sigs)
	close(done)
	wg.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if st, ok := exit.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			return 128 + int(st.Signal())
		}
		return exit.ExitCode()
	}
	if err != nil {
		fmt.Fprintf(errOut, "sandbox: %v\n", err)
		return 1
	}
	return 0
}

// carry relays each connection on ln to the proxy's socket sock until ln is closed. A run of Accept failures is
// logged to stderr, with the sandbox's own errors.
func carry(ln net.Listener, sock string, stderr io.Writer) {
	logf := func(format string, args ...any) { fmt.Fprintf(stderr, "sandbox: "+format+"\n", args...) }
	acceptloop.Run(context.Background(), ln, logf, func(c net.Conn) {
		go func() {
			defer c.Close()
			u, err := net.Dial("unix", sock)
			if err != nil {
				return
			}
			defer u.Close()
			go func() { _, _ = io.Copy(u, c); _ = u.(*net.UnixConn).CloseWrite() }()
			_, _ = io.Copy(c, u)
		}()
	})
}
