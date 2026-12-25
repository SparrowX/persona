package nodekit

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

// VisitorLeft says whose request one from line (the process that asks, then its parents) is by the parent of a visitor's
// program (RunVisitor) alone, whatever a runtime tells to run there: what runs below it is that session's for as long as it
// runs, the program itself, what it started and what has left it, also once the session has ended. It is unsure, of a
// session it cannot name, where the session is not known. An Agent in a terminal (inPane) is told by the terminal, whoever
// started the program that keeps the terminals.
func VisitorLeft(line []int, visitor func(session string) bool, inPane func(pid int) bool) (session string, unsure []string) {
	mark, program, below := belowVisitorsParent(line)
	switch {
	case mark == "" || program == 0 && slices.ContainsFunc(below, inPane):
		return "", nil
	case visitor(mark):
		return mark, nil
	}
	return "", []string{mark, ""} // two: a request that names the only one there may be would be let through
}

// VisitorRunFeature is the node hello feature of a node that answers runtime.visitor_run.
const VisitorRunFeature = "visitor_run"

// VisitorRun answers a runtime that is about to start the program of a session's own process what to put in front of it:
// {"command": [...]}, empty for a session that is not a visitor's, or where the system needs none. loaded is why the
// records are not there, nil when they are.
func VisitorRun(params json.RawMessage, bin string, loaded error, visitor func(session string) bool) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := cmp.Or(loaded, json.Unmarshal(params, &p)); err != nil {
		return nil, err
	}
	return map[string]any{"command": VisitorArgv(bin, p.SessionID, []string{}, visitor)}, nil
}

// VisitorArgv is argv, the program of session, run as a visitor's when the session is one: argv itself where nothing goes
// in front, so an empty one is never nil for it.
func VisitorArgv(bin, session string, argv []string, visitor func(session string) bool) []string {
	if front := VisitorRunPrefix(bin, session); len(front) > 0 && visitor(session) {
		return append(front, argv...)
	}
	return argv
}

// VisitorRunCommand is the personad command that stands before the program of a visitor's session (RunVisitor): personad
// visitor-run <mark> -- <program> [args…]. The mark is the session, or what else the program was started as.
const VisitorRunCommand = "visitor-run"

// VisitorTerminal is the mark of a program started in a terminal, whose session is not known before it runs.
const VisitorTerminal = "terminal"

const keepFlag = "--keep"

// VisitorRunPrefix is what goes in front of a program to run it as mark's with bin, this personad (nil where the system
// has no such parent: the program runs as it is).
func VisitorRunPrefix(bin, mark string) []string {
	if !keepsVisitors || bin == "" || mark == "" {
		return nil
	}
	return []string{bin, VisitorRunCommand, mark, "--"}
}

// VisitorTyped is command, as a shell reads it, run so as mark's when it is program itself with arguments. A launcher of
// another name may be one of the shell's own, which nothing but the shell can run: it stays as it is.
func VisitorTyped(bin, mark, command, program string, quote func(string) string) string {
	if command == program || strings.HasPrefix(command, program+" ") {
		for _, part := range slices.Backward(VisitorRunPrefix(bin, mark)) {
			command = quote(part) + " " + command
		}
	}
	return command
}

// belowVisitorsParent finds in line (a process, then its parents) the parent kept for a visitor's program: its mark, the
// program when line goes through it (0: the process has left it), and below, the part of line under that parent. mark is ""
// where there is none. Of several the outermost counts, which nothing below it can choose.
func belowVisitorsParent(line []int) (mark string, program int, below []int) {
	for i, pid := range slices.Backward(line) {
		if mark, runs := keptVisitor(pid); mark != "" && i > 0 {
			if line[i-1] != runs {
				runs = 0
			}
			return mark, runs, line[:i]
		}
	}
	return "", 0, nil
}
