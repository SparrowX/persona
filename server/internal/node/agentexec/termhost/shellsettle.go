package termhost

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Shell settle timing defaults shared by the node's typed start path and startup-question handling.
const (
	ShellSettleWait   = 15 * time.Second
	ShellQuietFor     = 600 * time.Millisecond
	ShellQuestionWait = 20 * time.Second
	ShellSettlePoll   = 200 * time.Millisecond
	KeptQuestionWait  = time.Second
	KeptStartWait     = 10 * time.Minute
)

// shellQuestions are the last lines of a screen whose shell waits for an answer before its prompt: a yes/no question
// ([Y/n], [y/N], (y/n), (yes/no)), a key to press, and oh-my-zsh's update question by its words; and, since #10365,
// the ones a typed line would otherwise be read into (a key each, or the whole line as an answer or a password):
// compinit's insecure directories, ssh's unknown host key, zsh-newuser-install's menu, powerlevel10k's wizard (where
// the tab's environment could not turn it off), RVM's project file trust, and a password or passphrase.
var shellQuestions = []*lazyre.Regexp{
	lazyre.New(`\[[Yy]/[Nn]\]\s*[:?]?\s*$`),
	lazyre.New(`\((?:[Yy]|[Yy]es)/(?:[Nn]|[Nn]o)\)\s*[:?]?\s*$`),
	askPressKey, askUpdate, askCompinit, askSSHHostKey, askNewUser, askP10k, askRVM, askSecret,
}

// The startup questions QuestionChoices tells apart by their words.
var (
	askCompinit   = lazyre.New(`\[[yY]\] or abort compinit \[[nN]\]\?\s*$`)
	askSSHHostKey = lazyre.New(`(?i)continue connecting \(yes/no(?:/\[fingerprint\])?\)\?\s*$`)
	askNewUser    = lazyre.New(`Type one of the keys in parentheses`)
	askP10k       = lazyre.New(`(?i)^choice \[[a-z0-9]+\]:\s*$`)
	askRVM        = lazyre.New(`c\[ancel\]>\s*$`)
	askSecret     = lazyre.New(`(?i)(?:pass(?:word|phrase)[^:]*|\[sudo\] password for \S+):\s*$`)
	askUpdate     = lazyre.New(`(?i)would you like to (?:update|check for updates)\b`)
	askPressKey   = lazyre.New(`(?i)\bpress (?:enter|return|any key)\b`)
	// askYesNo is a [Y/n] or (y/n) question, its capital the answer Enter gives (yes, no); askYesNoWords one that wants
	// the words.
	askYesNo      = lazyre.New(`[\[(]([Yy])(?:es)?/([Nn])(?:o)?[\])]\s*[:?]?\s*$`)
	askYesNoWords = lazyre.New(`\((?:[Yy]es)/(?:[Nn]o)\)\s*[:?]?\s*$`)
)

// ShellChoice is one answer to a startup question that the app may give (start.continue): id is its stable name,
// label is the keys as the terminal names them, and keys is what is pressed (Persona's key names). All fields are
// unexported so the package adds no exported-record shape.
type ShellChoice struct {
	id    string
	label string
	keys  []string
}

// ID is the stable choice name.
func (c ShellChoice) ID() string { return c.id }

// Label is the terminal-facing key label.
func (c ShellChoice) Label() string { return c.label }

// Keys returns a copy of the Persona key names to send for this choice.
func (c ShellChoice) Keys() []string { return append([]string(nil), c.keys...) }

// ShellAsk is how a startup question is answered from the app: its kind, the answers offered (only these are ever
// typed), whether it reads a whole line or one key, whether it reads a secret (Ctrl-C only), and the answer Enter
// alone gives ("" when unspecified). All fields are unexported.
type ShellAsk struct {
	kind      string
	choices   []ShellChoice
	lineMode  bool
	singleKey bool
	secret    bool
	def       string
}

// Kind is the startup-question kind.
func (a ShellAsk) Kind() string { return a.kind }

// Choices returns the offered choices.
func (a ShellAsk) Choices() []ShellChoice { return append([]ShellChoice(nil), a.choices...) }

// LineMode reports whether the question reads a whole line.
func (a ShellAsk) LineMode() bool { return a.lineMode }

// SingleKey reports whether the question reads a single key without Enter.
func (a ShellAsk) SingleKey() bool { return a.singleKey }

// Secret reports whether the question reads a password or passphrase.
func (a ShellAsk) Secret() bool { return a.secret }

// Default is the choice Enter alone gives, or "" when unspecified.
func (a ShellAsk) Default() string { return a.def }

// Choice returns the offered answer named id.
func (a ShellAsk) Choice(id string) (ShellChoice, bool) {
	for _, c := range a.choices {
		if c.id == id {
			return c, true
		}
	}
	return ShellChoice{}, false
}

// Args returns the question's refusal arguments as typed string values: its kind, comma-joined choice ids, and
// line_mode, secret and default when set.
func (a ShellAsk) Args() map[string]string {
	ids := make([]string, len(a.choices))
	for i, c := range a.choices {
		ids[i] = c.id
	}
	m := map[string]string{
		proto.ShellAskKind:    a.kind,
		proto.ShellAskChoices: strings.Join(ids, ","),
	}
	if a.lineMode {
		m[proto.ShellAskLineMode] = "true"
	}
	if a.secret {
		m[proto.ShellAskSecret] = "true"
	}
	if a.def != "" {
		m[proto.ShellAskDefault] = a.def
	}
	return m
}

// The answers a startup question is offered.
var (
	choiceEnter  = ShellChoice{id: "enter", label: "Enter", keys: []string{"enter"}}
	choiceCancel = ShellChoice{id: "cancel", label: "Ctrl-C", keys: []string{"ctrl+c"}}
	choiceNoWord = ShellChoice{id: "no", label: "no", keys: []string{"n", "o", "enter"}}
)

// keyChoice is the answer that is one key, k (a letter or a digit), labelled as the question shows it.
func keyChoice(k, label string) ShellChoice {
	return ShellChoice{id: strings.ToLower(k), label: label, keys: []string{strings.ToLower(k)}}
}

// QuestionChoices is how line, a startup question (ShellQuestion), is answered from the app. A secret prompt is
// offered Ctrl-C alone, and ssh's unknown host key only "no" or Ctrl-C: trusting a key is decided at the computer. A
// question with nothing to choose from (one it does not know) is offered nothing.
func QuestionChoices(line string) ShellAsk {
	lineMode := strings.HasSuffix(strings.TrimSpace(line), ":") // read -p "… [Y/n]: " reads a line (oh-my-bash)
	switch {
	case askSecret.MatchString(line):
		return ShellAsk{kind: "secret", choices: []ShellChoice{choiceCancel}, lineMode: true, secret: true}
	case askSSHHostKey.MatchString(line):
		return ShellAsk{kind: "ssh_host_key", choices: []ShellChoice{choiceNoWord, choiceCancel}, lineMode: true}
	case askCompinit.MatchString(line): // read -q: one key, y or n, echoed after the question
		return ShellAsk{kind: "compinit", choices: []ShellChoice{keyChoice("y", "y"), keyChoice("n", "n")}, singleKey: true}
	case askNewUser.MatchString(line): // read -k; q leaves it for next time, 0 writes a ~/.zshrc with only a comment
		return ShellAsk{kind: "zsh_newuser", choices: []ShellChoice{keyChoice("q", "q"), keyChoice("0", "0")}, singleKey: true}
	case askP10k.MatchString(line): // read -k; its other answers are about how glyphs look: those are for the computer
		return ShellAsk{kind: "p10k_wizard", choices: []ShellChoice{keyChoice("q", "q")}, singleKey: true}
	case askRVM.MatchString(line): // read: a line
		return ShellAsk{kind: "rvm_trust", choices: []ShellChoice{keyChoice("n", "n"), keyChoice("c", "c")}, lineMode: true}
	case askYesNoWords.MatchString(line):
		return ShellAsk{kind: "yes_no", choices: []ShellChoice{{id: "yes", label: "yes", keys: []string{"y", "e", "s", "enter"}}, choiceNoWord},
			lineMode: true}
	}
	kind := "yes_no"
	if askUpdate.MatchString(line) {
		kind = "update"
	}
	if m := askYesNo.FindStringSubmatch(line); m != nil {
		// oh-my-zsh's update question reads one key (read -k 1); oh-my-bash's ends in a colon and reads a line
		ask := ShellAsk{kind: kind, choices: []ShellChoice{keyChoice(m[1], m[1]), keyChoice(m[2], m[2]), choiceEnter}, lineMode: lineMode,
			singleKey: kind == "update" && !lineMode}
		switch {
		case m[1] == "Y" && m[2] == "n":
			ask.def = "y"
		case m[1] == "y" && m[2] == "N":
			ask.def = "n"
		}
		return ask
	}
	if askPressKey.MatchString(line) {
		return ShellAsk{kind: "press_key", choices: []ShellChoice{choiceEnter}}
	}
	return ShellAsk{kind: kind}
}

// OfferedAnswer resolves choice among the answers offered for line, refusing anything outside the offered set and
// anything other than Ctrl-C for a secret prompt.
func OfferedAnswer(line, choice string) (ShellAsk, ShellChoice, bool) {
	ask := QuestionChoices(line)
	c, ok := ask.Choice(choice)
	if !ok || ask.secret && c.id != choiceCancel.id {
		return ask, ShellChoice{}, false
	}
	return ask, c, true
}

// ShellQuestion returns the last non-empty line of screen when it asks a startup question, else "".
func ShellQuestion(screen string) string {
	last := lastNonEmptyLine(screen)
	for _, q := range shellQuestions {
		if q.MatchString(last) {
			return last
		}
	}
	return ""
}

func lastNonEmptyLine(screen string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// SettleShellDeps supplies the live pane reading and foreground shell checks for SettleShell.
type SettleShellDeps interface {
	ReadPane(ctx context.Context, pane, source string, lines int) (string, error)
	IsNoScreen(err error) bool
	ShellBackOrUnknown(ctx context.Context, pane string) bool
}

// SettleShell waits until the new tab's shell on pane is at rest (only shells in front and screen quiet for quiet),
// or until settle elapses. If a startup question stays on the last line for ask, it returns waiting=true with the
// question line and recent screen text.
func SettleShell(ctx context.Context, d SettleShellDeps, pane string, settle, quiet, ask, poll time.Duration) (question, fullScreen string, waiting bool, err error) {
	if poll <= 0 {
		poll = ShellSettlePoll
	}
	began := time.Now()
	last, since := "", began
	var asked time.Time // since when a question has been on screen
	for {
		screen, rerr := d.ReadPane(ctx, pane, "visible", 60)
		if rerr != nil && !d.IsNoScreen(rerr) {
			return "", "", false, nil
		}
		now := time.Now()
		if screen != last {
			last, since = screen, now
		}
		if q := ShellQuestion(screen); q != "" {
			if asked.IsZero() {
				asked = now
			}
			if now.Sub(asked) >= ask {
				full, ferr := d.ReadPane(ctx, pane, "recent-unwrapped", 30)
				if ferr != nil || strings.TrimSpace(full) == "" {
					full = screen
				}
				return q, full, true, nil
			}
		} else {
			asked = time.Time{}
			if strings.TrimSpace(screen) != "" && now.Sub(since) >= quiet && d.ShellBackOrUnknown(ctx, pane) {
				return "", "", false, nil
			}
			if now.Sub(began) >= settle {
				return "", "", false, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", "", false, ctx.Err()
		case <-time.After(poll):
		}
	}
}
