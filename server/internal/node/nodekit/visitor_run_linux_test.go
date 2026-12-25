package nodekit

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/nwverse/persona/server/internal/procinfo"
)

const mark = "visitor-1"

func command(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	args := append(VisitorRunPrefix(os.Args[0], mark), "sh", "-c", script)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = t.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

func start(t *testing.T, cmd *exec.Cmd) *bufio.Reader {
	t.Helper()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return bufio.NewReader(out)
}

func line(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	got := make(chan string, 1)
	go func() { s, _ := r.ReadString('\n'); got <- strings.TrimSpace(s) }()
	select {
	case s := <-got:
		return s
	case <-time.After(10 * time.Second):
		t.Fatal("the program says nothing")
		return ""
	}
}

func number(t *testing.T, r *bufio.Reader) int {
	t.Helper()
	n, err := strconv.Atoi(line(t, r))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func parents(pid int) (line []int) {
	for ; pid > 1; pid, _ = procinfo.Parent(pid) {
		line = append(line, pid)
	}
	return line
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond) // nothing tells what becomes of a process that is no child
	defer tick.Stop()
	for end := time.Now().Add(10 * time.Second); !ok(); <-tick.C {
		if time.Now().After(end) {
			t.Fatal("waited in vain for " + what)
		}
	}
}

func runs(pid int) bool { return procinfo.StartMark(pid) != "" }

// The caller sees the program end as it would without the processes before it.
func TestEndsAsTheProgramDoes(t *testing.T) {
	for script, want := range map[string]syscall.WaitStatus{
		"exit 0": 0, "exit 7": 7 << 8, "kill -TERM $$": syscall.WaitStatus(syscall.SIGTERM), "kill -KILL $$": syscall.WaitStatus(syscall.SIGKILL),
		"kill -SEGV $$": (128 + 11) << 8, "exec /no/such": 127 << 8,
	} {
		cmd := command(t, script)
		_ = cmd.Run()
		if got := cmd.ProcessState.Sys().(syscall.WaitStatus); got != want {
			t.Errorf("%q ended as %#x, want %#x", script, got, want)
		}
	}
	cmd := exec.Command(os.Args[0], append(VisitorRunPrefix(os.Args[0], mark)[1:], "/no/such")...)
	if out, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 127 || !strings.Contains(string(out), "/no/such") {
		t.Errorf("a missing program: %v, %q", cmd.ProcessState, out)
	}
}

// Its input, output, environment and ignored signals are the caller's, and it is seen to close its output.
func TestTheProgramGetsWhatTheCallerGives(t *testing.T) {
	cmd := command(t, `read x; echo "$x $GIVEN"; echo err >&2; exec >&- 2>&-; read y; exit 3`)
	cmd.Env = append(os.Environ(), "GIVEN=env")
	in, _ := cmd.StdinPipe()
	errs, _ := cmd.StderrPipe()
	out := start(t, cmd)
	fmt.Fprintln(in, "in")
	if got := line(t, out); got != "in env" {
		t.Errorf("it said %q", got)
	}
	if rest, err := io.ReadAll(out); err != nil || len(rest) > 0 {
		t.Errorf("after it closed its output: %q, %v", rest, err)
	}
	if got, _ := io.ReadAll(errs); string(got) != "err\n" {
		t.Errorf("its errors: %q", got)
	}
	_ = in.Close()
	if _ = cmd.Wait(); cmd.ProcessState.ExitCode() != 3 {
		t.Errorf("it ended as %v", cmd.ProcessState)
	}
	ignoring := exec.Command("sh", append([]string{"-c", `trap "" HUP; "$@"`, "-"}, command(t, "kill -HUP $$; echo lives").Args...)...)
	if got, err := ignoring.Output(); string(got) != "lives\n" {
		t.Errorf("a program started to ignore a signal: %q, %v", got, err)
	}
}

// A signal to the caller's process, or to its group, reaches the program and its group once.
func TestSignalsReachTheProgram(t *testing.T) {
	for _, group := range []bool{false, true} {
		cmd := command(t, `trap 'echo term' TERM; trap 'echo int; exit 5' INT; echo ready; while :; do sleep .05; done`)
		out := start(t, cmd)
		line(t, out)
		to := cmd.Process.Pid
		if group {
			to = -to
		}
		_ = syscall.Kill(to, syscall.SIGTERM)
		if got := line(t, out); got != "term" {
			t.Errorf("group %v: %q", group, got)
		}
		_ = syscall.Kill(to, syscall.SIGINT)
		if got := line(t, out); got != "int" { // no second term before it
			t.Errorf("group %v: %q", group, got)
		}
		if _ = cmd.Wait(); cmd.ProcessState.ExitCode() != 5 {
			t.Errorf("group %v: ended as %v", group, cmd.ProcessState)
		}
	}
	// Killed, it takes the program along, and nothing stays.
	cmd := command(t, `echo $$; echo $PPID; exec sleep 300`)
	out := start(t, cmd)
	program, parent := number(t, out), number(t, out)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	eventually(t, "the program to end", func() bool { return !runs(program) && !runs(parent) })
	cmd = command(t, `echo $$; echo $PPID; exec sleep 300`)
	out = start(t, cmd)
	program, parent = number(t, out), number(t, out)
	_ = syscall.Kill(parent, syscall.SIGKILL)
	if _ = cmd.Wait(); cmd.ProcessState.ExitCode() != 126 {
		t.Errorf("without the program's parent it ended as %v", cmd.ProcessState)
	}
	eventually(t, "the program to end without its parent", func() bool { return !runs(program) })
}

// What leaves the program is told as its own while it runs, also after the program has ended, and nothing stays after it.
func TestWhatLeavesTheProgramIsKept(t *testing.T) {
	for name, c := range map[string]struct {
		form  string
		group bool // it stays in the program's group, and ends with it
	}{
		"setsid":         {`(setsid sh -c "$BODY" &)`, false},
		"double fork":    {`( ( sh -c "$BODY" & ) & )`, true},
		"nohup":          {`(nohup sh -c "$BODY" >/dev/null 2>&1 &)`, true},
		"nohup, setsid":  {`(nohup setsid sh -c "$BODY" >/dev/null 2>&1 &)`, false},
		"no environment": {`(env -i setsid setsid sh -c "$BODY" >/dev/null 2>&1 &)`, false},
	} {
		t.Run(name, func(t *testing.T) {
			said := filepath.Join(t.TempDir(), "pid")
			cmd := command(t, `BODY="echo \$\$ > `+said+`.new; mv `+said+`.new `+said+`; exec sleep 300"; echo $$; echo $PPID; `+c.form+`; read x`)
			in, _ := cmd.StdinPipe()
			out := start(t, cmd)
			program, parent := number(t, out), number(t, out)
			var left int
			eventually(t, "the command", func() bool {
				b, _ := os.ReadFile(said)
				left, _ = strconv.Atoi(strings.TrimSpace(string(b)))
				return left > 0
			})
			t.Cleanup(func() { _ = syscall.Kill(left, syscall.SIGKILL) })
			eventually(t, "the command to leave the program", func() bool { p, _ := procinfo.Parent(left); return p == parent })
			if got, through, below := belowVisitorsParent(parents(left)); got != mark || through != 0 || len(below) != 1 || below[0] != left {
				t.Errorf("while the program runs it is %q's, through %d, below %v", got, through, below)
			}
			if got, through, _ := belowVisitorsParent(parents(program)); got != mark || through != program {
				t.Errorf("the program itself is %q's, through %d", got, through)
			}
			_ = in.Close()
			_ = cmd.Wait()
			if c.group {
				eventually(t, "the command to end with the program", func() bool { return !runs(left) })
			} else {
				if got, _, _ := belowVisitorsParent(parents(left)); got != mark {
					t.Errorf("after the program ended it is %q's", got)
				}
				if _, through, _ := belowVisitorsParent([]int{program, parent}); through != 0 {
					t.Error("the ended program is still taken for the one that runs")
				}
			}
			_ = syscall.Kill(left, syscall.SIGKILL)
			eventually(t, "the parent to end", func() bool { return !runs(parent) })
		})
	}
	t.Run("nothing left", func(t *testing.T) {
		cmd := command(t, `echo $PPID; sleep .01 & exit 0`)
		parent := number(t, start(t, cmd))
		_ = cmd.Wait()
		eventually(t, "the parent to end", func() bool { return !runs(parent) })
	})
	t.Run("another mark", func(t *testing.T) { // what is below one cannot take another's
		script := strings.Join(VisitorRunPrefix(os.Args[0], "visitor-2"), " ") + ` sh -c '(setsid sh -c "echo \$\$; exec sleep 300" &); exec sleep 300'`
		cmd := command(t, `(setsid `+script+` &); exec sleep 300`)
		out := start(t, cmd)
		left := number(t, out)
		inner := parents(left)[2] // what the program started; killed, it takes the inner program along
		t.Cleanup(func() { _, _ = syscall.Kill(left, syscall.SIGKILL), syscall.Kill(inner, syscall.SIGKILL) })
		eventually(t, "the command to leave", func() bool {
			outer, _ := procinfo.Parent(left)
			_, program := keptVisitor(outer)
			return program > 0
		})
		eventually(t, "it to be the outer one's", func() bool { got, _, _ := belowVisitorsParent(parents(left)); return got == mark })
	})
}

// A command that runs under the id of the program after that has ended is the session's like every other there.
func TestTheProgramsIDIsAnothersOnceItEnded(t *testing.T) {
	cmd := command(t, `echo $$; echo $PPID; (setsid sh -c 'echo $$; exec sleep 300' &); read x`)
	in, _ := cmd.StdinPipe()
	out := start(t, cmd)
	program, parent, left := number(t, out), number(t, out), number(t, out)
	t.Cleanup(func() { _ = syscall.Kill(left, syscall.SIGKILL) })
	eventually(t, "the command to leave the program", func() bool { p, _ := procinfo.Parent(left); return p == parent })
	_ = in.Close()
	_ = cmd.Wait()
	for _, line := range [][]int{{left, parent}, {program, parent}, {left, program, parent}} {
		if got, unsure := VisitorLeft(line, func(string) bool { return true }, func(int) bool { return false }); got != mark || len(unsure) > 0 {
			t.Errorf("%v is %q's (%q)", line, got, unsure)
		}
	}
}

// In a terminal the program is in the foreground: it reads, is interrupted, stopped and continued as without the parent.
func TestInATerminal(t *testing.T) {
	cmd := exec.Command("bash", "--norc", "--noprofile", "-i")
	cmd.Env = append(os.Environ(), "PS1=$ ", "HISTFILE=")
	tty, err := pty.Start(cmd)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = tty.Close(); _ = cmd.Wait() })
	var seen strings.Builder
	got := make(chan string, 256)
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := tty.Read(b)
			if err != nil {
				return
			}
			got <- string(b[:n])
		}
	}()
	say := func(send, want string) {
		t.Helper()
		seen.Reset()
		_, _ = io.WriteString(tty, send)
		for end := time.After(10 * time.Second); !strings.Contains(seen.String(), want); {
			select {
			case s := <-got:
				seen.WriteString(s)
			case <-time.After(500 * time.Millisecond):
				if send < " " { // a key that bash may take before it reads
					_, _ = io.WriteString(tty, send)
				}
			case <-end:
				t.Fatalf("after %q no %q in %q", send, want, seen.String())
			}
		}
	}
	program := filepath.Join(t.TempDir(), "program")
	script := "#!/bin/bash\ntrap 'echo got-int' INT\nwhile echo ask-me; do read x && echo \"got-<$x>\"; [ \"$x\" = quit ] && exit 9; done\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	say(strings.Join(VisitorRunPrefix(os.Args[0], mark), " ")+" "+program+"\n", "ask-me\r\n")
	say("one\n", "got-<one>")
	say("\x03", "got-int")
	say("\n", "ask-me")
	say("\x1a", "Stopped")
	say("echo shell-$((1+1))\n", "shell-2")
	say("fg\n", program)
	say("two\n", "got-<two>")
	say("quit\n", "$ ")
	say("echo code-$?\n", "code-9")
}
