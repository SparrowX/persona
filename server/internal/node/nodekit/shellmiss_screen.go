package nodekit

import (
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// ShellMiss is a shell's own line saying it could not run a command, read off a start's screen.
type ShellMiss struct {
	word, kind, shell, line string
	afterLast               bool
}

// Word is the command the shell could not run, as it names it: a name or a path.
func (m ShellMiss) Word() string { return m.word }

// Kind is ShellMissNotFound, ShellMissNoSuchFile or ShellMissPermission.
func (m ShellMiss) Kind() string { return m.kind }

// Shell is the shell the line names (bash, zsh, dash…); "" when it names none (a zsh function, Ubuntu's handler).
func (m ShellMiss) Shell() string { return m.shell }

// Line is the line as printed.
func (m ShellMiss) Line() string { return m.line }

// AfterLast says whether the line comes after the last one holding the start's anchor: a shell slow to read its rc file
// has the terminal echo the typed command first, then prints the rc file's own lines, then its prompt and the command
// again; only what comes after that is the command's.
func (m ShellMiss) AfterLast() bool { return m.afterLast }

// shellMissWords are what any of shellMissLines has in it: a screen without one is not read again for them.
var shellMissWords = []string{"not found", "No such file", "no such file", "ermission denied", "Unknown command",
	"bad interpreter", "not executable", "cannot run its program"}

// MayHaveShellMiss: the screen has a word of a shell's not-found line, or a line a shell prefixed with its name, which
// is how a not-found line in another language starts (localShellMiss).
func MayHaveShellMiss(screen string) bool {
	for _, w := range shellMissWords {
		if strings.Contains(screen, w) {
			return true
		}
	}
	for _, l := range strings.Split(screen, "\n") {
		if prefix, _, ok := cutShellPrefix(l); ok && shellPrefix(prefix) != "" {
			return true
		}
	}
	return false
}

// cutShellPrefix splits a line at its first colon, ASCII or full-width: the prefix a shell puts before its own lines.
func cutShellPrefix(line string) (prefix, rest string, ok bool) {
	line = strings.TrimSpace(line)
	i := strings.IndexAny(line, ":：")
	if i <= 0 {
		return "", "", false
	}
	_, size := utf8.DecodeRuneInString(line[i:])
	return line[:i], line[i+size:], true
}

// shellPrefix is the shell a line's prefix names ("bash", "-bash", "/bin/bash", "zsh"), "" when it names none.
func shellPrefix(prefix string) string {
	shell := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(prefix), "-"), ".exe")
	if strings.ContainsAny(prefix, " \t") || !host.ShellProgram(shell) && shell != "mksh" {
		return ""
	}
	return shell
}

// localShellMiss reads line as a shell's not-found line in another language, for a command known names (the start's
// own: its program, claude, the start file). bash translates its messages with gettext and glibc its errors, so the
// same line reads "bash: 行 1: cc: 未找到命令" (zh_CN), "bash: Zeile 1: cc: Kommando nicht gefunden" (de),
// "bash: ligne 1 : exec: cc : non trouvé" (fr) or "bash: /opt/p/personad: 没有那个文件或目录": no table of wordings
// can keep up, so the line is read by its shape. It starts with a shell's name or the start file, then colon-separated
// parts (ASCII or full-width), one of which is a known command and another the shell's words. A line of Claude's output
// quoting one does not start with a shell's name. The kind cannot be read from the words: a path is taken as not there.
func localShellMiss(line string, known func(string) bool, startFile string) (ShellMiss, bool) {
	line = strings.TrimSpace(line)
	if len(line) > 512 {
		return ShellMiss{}, false
	}
	prefix, rest, ok := cutShellPrefix(line)
	if !ok {
		return ShellMiss{}, false
	}
	shell := shellPrefix(prefix)
	if shell == "" && (startFile == "" || prefix != startFile) {
		return ShellMiss{}, false
	}
	// Match the known path before splitting fields: a Windows drive colon belongs to the path, and gettext may
	// put a space before the message separator. A suffix such as .old must still name a different file.
	if tail, ok := strings.CutPrefix(strings.TrimSpace(rest), startFile); shell != "" && startFile != "" && ok && known(startFile) {
		for _, separator := range []string{":", "："} {
			if reason, ok := strings.CutPrefix(strings.TrimSpace(tail), separator); ok && strings.TrimSpace(reason) != "" {
				return ShellMiss{word: startFile, kind: ShellMissNoSuchFile, shell: shell, line: line}, true
			}
		}
	}
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == ':' || r == '：' })
	word, others := "", 0
	for _, part := range parts {
		part = strings.Trim(strings.TrimSpace(part), "'\"‘’“”「」")
		switch {
		case part == "":
		case word == "" && known(part):
			word = part
		default:
			others++
		}
	}
	if word == "" || others == 0 {
		return ShellMiss{}, false
	}
	kind := ShellMissNotFound
	if strings.Contains(word, "/") {
		kind = ShellMissNoSuchFile
	}
	return ShellMiss{word: word, kind: kind, shell: shell, line: line}, true
}

func shellMissOf(line string) (ShellMiss, bool) {
	word, kind, shell, ok := ParseShellMiss(line)
	if !ok {
		return ShellMiss{}, false
	}
	return ShellMiss{word: word, kind: kind, shell: shell, line: strings.TrimSpace(line)}, true
}

// startFileShellMiss handles Bash errors that name the exact start file. A drive colon or spaces in its path do not
// fit the ordinary shell-error patterns.
func startFileShellMiss(line, startFile string, known func(string) bool) (ShellMiss, bool) {
	if startFile == "" {
		return ShellMiss{}, false
	}
	line = strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(line, startFile+": "); ok {
		if m, ok := shellMissOf("bash: " + rest); ok {
			m.line = line
			return m, true
		}
		if known != nil {
			if m, ok := localShellMiss("bash: "+rest, known, ""); ok {
				m.line = line
				return m, true
			}
		}
	}
	if prefix, rest, ok := cutShellPrefix(line); ok && shellPrefix(prefix) != "" {
		if reason, ok := strings.CutPrefix(strings.TrimSpace(rest), startFile+": "); ok {
			if m, ok := shellMissOf(prefix + ": /start-file: " + reason); ok {
				m.word, m.line = startFile, line
				return m, true
			}
		}
	}
	return ShellMiss{}, false
}

// fishTrace is a line of fish's backtrace after an error in a function, which repeats the function's arguments (the
// anchor with them): "in function 'cc' with arguments '--session-id …'" (fish 3), "with parameter list '…'" (fish 2).
var fishTrace = lazyre.New(`^\s*(?:in function '[^']*' with arguments '|with parameter list ')`)

// ShellMisses are the not-found lines of screen after its first line holding anchor (the session id the start typed):
// what came before it, an adopted pane's older scrollback, is not this start's. fish's backtrace holds the anchor too
// but is no echo of the command: it does not move the last one. A line in another language counts when it names a
// command known has (localShellMiss); known nil reads English lines only.
func ShellMisses(screen, anchor string, known func(string) bool, startFile string) []ShellMiss {
	if anchor == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	first, last := -1, -1
	for i, l := range lines {
		if strings.Contains(l, anchor) {
			if first < 0 {
				first = i
			}
			if !fishTrace.MatchString(l) {
				last = i
			}
		}
	}
	if first < 0 {
		return nil
	}
	var out []ShellMiss
	for i := first + 1; i < len(lines); i++ {
		if strings.Contains(lines[i], anchor) {
			continue
		}
		m, ok := shellMissOf(lines[i])
		if !ok {
			m, ok = startFileShellMiss(lines[i], startFile, known)
		}
		if !ok && known != nil {
			m, ok = localShellMiss(lines[i], known, startFile)
		}
		if ok {
			m.afterLast = i > last
			out = append(out, m)
		}
	}
	return out
}

// shellParseErrors are a shell's lines for a typed line it could not parse (zsh, bash, fish), and shellContinuation the
// prompt of one that waits for a quote to close (zsh's quote> / dquote>): what is left of a start line whose head was
// eaten.
var (
	shellParseErrors = []*lazyre.Regexp{
		lazyre.New(`^[^\s:]+(?::\d+)?: parse error near\b`),
		lazyre.New(`^[^\s:]+(?:: line \d+)?: syntax error near unexpected token\b`),
		lazyre.New(`^fish: Unexpected end of string, quotes are not balanced$`),
	}
	shellContinuation = lazyre.New(`^(?:[a-z]+ )*(?:quote|dquote|bquote)>\s*$`)
	// PowerShell 5.1 prints CategoryInfo ... ParserError; PowerShell 7 starts with ParserError and prints
	// Unexpected token details. An unterminated string likewise carries ParserError / TerminatorExpectedAtEndOfString.
	powerShellParseError = lazyre.New(`^(?:ParserError:|.*:\s*ParserError:|.*\bUnexpected token\b)`)
)

// ShellContinuation: line is the prompt of a shell waiting for a quote to close.
func ShellContinuation(line string) bool { return shellContinuation.MatchString(line) }

// MayBeRejected: the screen has a word of a POSIX shell's parse error or ends on a continuation prompt. firstWord is
// the typed line's: PowerShell's words count only for a start that actually typed the PowerShell handoff ("&"). In
// particular, JavaScript's ordinary "Unexpected token" output cannot cause an extra full-screen read for a POSIX start.
func MayBeRejected(screen, firstWord string) bool {
	return strings.Contains(screen, "parse error") || strings.Contains(screen, "syntax error") ||
		strings.Contains(screen, "quotes are not balanced") || shellContinuation.MatchString(LastLine(screen)) ||
		firstWord == "&" && (strings.Contains(screen, "ParserError") || strings.Contains(screen, "Unexpected token"))
}

// RejectedLine is the line of screen saying the shell did not take the start's typed line as it was: a parse error
// after the last line holding anchor, or a continuation prompt at the bottom. "" when there is none.
func RejectedLine(screen, anchor, firstWord string) string {
	if anchor == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	first, last := -1, -1
	for i, l := range lines {
		if strings.Contains(l, anchor) && !fishTrace.MatchString(l) {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if last < 0 {
		return ""
	}
	from := last + 1
	if firstWord == "&" {
		// PowerShell repeats the typed command inside its parser-error block, so its error can precede the last anchor.
		from = first + 1
	}
	for _, l := range lines[from:] {
		l = strings.TrimSpace(l)
		for _, re := range shellParseErrors {
			if re.MatchString(l) {
				return l
			}
		}
		if firstWord == "&" && powerShellParseError.MatchString(l) {
			return l
		}
	}
	if l := LastLine(screen); shellContinuation.MatchString(l) {
		return l
	}
	return ""
}

// LastLine is screen's last line that is not blank, trimmed.
func LastLine(screen string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// LocalProgramMiss is LocalProgramLine for launcher on a start's screen, after the last line holding anchor: the
// program it names and the line as printed.
func LocalProgramMiss(screen, anchor, launcher string) (program, line string, ok bool) {
	i := strings.LastIndex(screen, anchor)
	if anchor == "" || i < 0 {
		return "", "", false
	}
	lines := strings.Split(screen[i:], "\n")
	for _, l := range lines {
		if program, ok := LocalProgramMissing(launcher, []string{l}); ok {
			return program, strings.TrimSpace(l), true
		}
	}
	return "", "", false
}
