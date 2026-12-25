package nodekit

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	keepsVisitors = true
	// The parent says which process is the program in its own name, which only it can change (at most 15 bytes).
	keeperName   = "visitor:%d"
	keeperResult = 3
)

// keptVisitor is the mark that process pid is kept as the parent for, and its program ("" it is none).
func keptVisitor(pid int) (mark string, program int) {
	line, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return "", 0
	}
	args := strings.SplitN(string(line), "\x00", 6)
	if len(args) < 6 || args[1] != VisitorRunCommand || args[2] != keepFlag || args[4] != "--" {
		return "", 0
	}
	name, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	_, _ = fmt.Sscanf(string(name), keeperName, &program)
	return args[3], program
}

// RunVisitor runs args (what follows VisitorRunCommand) and returns the exit code this process is to end with: the
// program's. Where a signal ended the program, the same one ends this process. What kept the program from starting is
// said on errs.
//
// Two processes stand before the program. The first is the one the caller started: it passes signals on and ends when the
// program does. The second is the program's parent, takes in what leaves the program, and ends once none of that is left.
// In a terminal the program is in the first one's process group, so that the terminal's keys and job control reach both;
// elsewhere it has a group of its own, which gets every signal, and what is left in that group ends with the program.
func RunVisitor(args []string, errs io.Writer) int {
	code, err := runVisitor(args)
	if err != nil {
		_, _ = fmt.Fprintln(errs, err)
	}
	return code
}

func runVisitor(args []string) (int, error) {
	if len(args) > 3 && args[0] == keepFlag && args[2] == "--" {
		return 126, keepVisitor(args[3], args[4:])
	} else if len(args) < 3 || args[1] != "--" {
		return 2, errors.New("usage: " + VisitorRunCommand + " <mark> -- <program> [args…]")
	}
	program, err := exec.LookPath(args[2])
	if err != nil {
		return 127, err
	}
	signals := caughtSignals(syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2)
	result, write, err := os.Pipe()
	if err != nil {
		return 126, err
	}
	parent := exec.Command("/proc/self/exe", append([]string{VisitorRunCommand, keepFlag, args[0], "--", program}, args[2:]...)...)
	parent.Args[0] = os.Args[0]
	parent.Stdin, parent.Stdout, parent.Stderr, parent.ExtraFiles = os.Stdin, os.Stdout, os.Stderr, []*os.File{write}
	if err := parent.Start(); err != nil {
		return 126, err
	}
	_ = write.Close()
	var to, status int32
	if binary.Read(result, binary.NativeEndian, &to) != nil {
		return 126, nil // the parent has said why
	}
	closeStdio()
	ended := make(chan error, 1)
	go func() { ended <- binary.Read(result, binary.NativeEndian, &status) }()
	for {
		select {
		case s := <-signals:
			if to < 0 || s == syscall.SIGTERM || s == syscall.SIGHUP { // the terminal gives the others to the program too
				_ = syscall.Kill(int(to), s.(syscall.Signal))
			}
		case err := <-ended:
			if err != nil {
				return 126, nil // the parent was killed
			}
			ws := syscall.WaitStatus(status)
			if !ws.Signaled() {
				return ws.ExitStatus(), nil
			}
			if s := ws.Signal(); slices.Contains([]syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGKILL, syscall.SIGTERM}, s) {
				signal.Reset(s)
				_ = syscall.Kill(os.Getpid(), s)
				select {} // until it does
			}
			return 128 + int(ws.Signal()), nil // as a shell says it: this process would report the signal as a crash of its own
		}
	}
}

// keepVisitor is RunVisitor's second process: it runs argv from the file program.
func keepVisitor(program string, argv []string) error {
	unix.CloseOnExec(keeperResult)
	result := os.NewFile(keeperResult, "result")
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return err
	}
	caughtSignals(syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM) // it ends with what it keeps, not before
	runtime.LockOSThread()                                                          // whose end the program is told of
	_, err := unix.IoctlGetTermios(0, unix.TCGETS)
	terminal := err == nil
	pid, err := syscall.ForkExec(program, argv, &syscall.ProcAttr{Env: os.Environ(), Files: []uintptr{0, 1, 2},
		Sys: &syscall.SysProcAttr{Setpgid: !terminal, Pdeathsig: syscall.SIGKILL}})
	if err != nil {
		return fmt.Errorf("%s: %w", program, err)
	}
	if _, err := syscall.Setsid(); err != nil { // who ends the terminal's processes, or the first one's group, leaves this one
		_ = syscall.Kill(pid, syscall.SIGKILL)
		return err
	}
	nameProgram := func(pid int) { _ = os.WriteFile("/proc/self/comm", fmt.Appendf(nil, keeperName, pid), 0) }
	nameProgram(pid)
	closeStdio()
	to := pid
	if !terminal {
		to = -pid
	}
	_ = binary.Write(result, binary.NativeEndian, int32(to))
	var ended atomic.Bool
	go func() { // the first process ends before the program only when it is killed: the program is then killed too
		for err := error(syscall.EINTR); err == syscall.EINTR; {
			_, err = unix.Poll([]unix.PollFd{{Fd: keeperResult}}, -1)
		}
		if !ended.Load() {
			_ = syscall.Kill(to, syscall.SIGKILL)
		}
	}()
	for {
		var status syscall.WaitStatus
		done, err := syscall.Wait4(-1, &status, 0, nil)
		if err != nil && err != syscall.EINTR {
			os.Exit(0) // no process is left
		}
		if done == pid && !ended.Swap(true) {
			nameProgram(0) // its id may be another process's from now on
			if to < 0 {
				_ = syscall.Kill(to, syscall.SIGKILL)
			}
			_ = binary.Write(result, binary.NativeEndian, int32(status))
		}
	}
}

// caughtSignals takes these signals, but for those this process was started to ignore, which the program is to ignore as well.
// They are caught rather than ignored, or the program would ignore them.
func caughtSignals(signals ...os.Signal) chan os.Signal {
	got := make(chan os.Signal, 16)
	if signals = slices.DeleteFunc(signals, signal.Ignored); len(signals) > 0 {
		signal.Notify(got, signals...)
	}
	return got
}

// closeStdio lets go of the program's input and output, so that whoever reads them sees the program close them.
func closeStdio() {
	null, err := unix.Open(os.DevNull, unix.O_RDWR|unix.O_CLOEXEC, 0)
	for fd := 0; fd < 3 && err == nil; fd++ {
		err = unix.Dup3(null, fd, 0)
	}
}
