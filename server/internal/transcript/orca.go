package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca (docs/integrations/orca.md "What Orca writes around a message") gives an agent it runs as a chat every message
// in one text with its own words around it: context in front (a bot's other chats, its open items, a memory file that
// changed, new rules, what an earlier agent said in the chat), a line saying that no person sent it, another agent's
// mail, a worker's brief, a group room's history, or a chat app's message between markers. Pieces are set apart by a
// blank line, now and then by one line break.
//
// Read as typed, all of it was the owner's bubble. Here the context is taken off, a run is a scheduled task's
// (Item.Source), a mail its sender's (Item.From), Orca's own prompts and an update of a bot's items a notice, and a chat
// app's message the words between its markers, under the writer's name when that is not the owner.
//
// Two rules decide every doubt: nothing the owner typed is hidden, and nothing anyone else wrote is shown as typed by
// them. The second is about more than looks: a line that reads as the owner's can answer an Agent's question and settle
// a decision (docs/assistant/owner-utterances.md), and a chat app's message, a mail or an event carries words of people
// and Agents that are not the owner. So a line is the owner's only when all of it was read and nothing in it names
// another writer:
//
//   - A message that starts as a chat app's or a mail but does not read to its end keeps its text as written, under the
//     app's name or as another session's. The text between markers is the person's and is not read again, whatever it
//     starts with.
//   - Context that has no end mark (new rules, SOUL.md: any text at all) is not cut off by a guess. It is kept as
//     written, folded (orcaLine.kept), up to the next thing Orca marks. When nothing marked follows, or that does not
//     read to its end, the message cannot be told from the context: the whole line stays with it, as Orca's. So does one
//     whose end mark is there twice, where anyone's words are in front of it (orcaCarried).

// ---- who runs the chat ----

// Every transcript says who ran it, so the reading needs no Orca at work: Claude Code writes the client that started it
// on each line (its entrypoint), a Codex rollout its originator on the first. Orca has named itself there since 1.4.272
// at least. The same words in any other session are as typed.
const (
	orcaEntrypoint = "orca"
	orcaOriginator = "orca_desktop"
)

// RunByOrca: the latest lines read are of a chat Orca runs.
func (m *Meta) RunByOrca() bool { return m.OrcaRollout || m.Entrypoint == orcaEntrypoint }

// inOrca: the line being read is of a chat Orca runs. A subagent's is not: what it is told and what it answers is
// between two agents.
func (m *Meta) inOrca() bool {
	if m.Codex {
		return m.OrcaRollout
	}
	return m.Entrypoint == orcaEntrypoint && !m.Sidechain && !m.tree.sidechain
}

// OrcaRollout reads from the first line of a transcript whether it is the rollout of a Codex chat Orca runs: what a
// reader that starts further on puts into its Meta. That line is about 20 KB, most of it instructions.
func OrcaRollout(r io.ReaderAt) bool {
	line, err := bufio.NewReaderSize(io.NewSectionReader(r, 0, 1<<20), 32<<10).ReadBytes('\n')
	return err == nil && orcaRolloutLine(line)
}

func orcaRolloutLine(first []byte) bool {
	if !bytes.Contains(first, []byte(orcaOriginator)) || !isCodexLine(first) {
		return false
	}
	m := Meta{Codex: true}
	parseCodexLine(1, first, &m)
	return m.OrcaRollout
}

// OrcaPrompt: line is a message to the agent of a Claude chat Orca runs, to be read whole however long it is: the words
// are behind Orca's context, which says who wrote them. A tool's result is none.
func OrcaPrompt(line []byte) bool {
	return bytes.Contains(line, []byte(`"entrypoint":"`+orcaEntrypoint+`"`)) && !bytes.Contains(line, []byte(`"tool_result"`))
}

// orcaWrapped: text is a message of a chat Orca runs with Orca's words around it, whatever the message itself quotes.
func (m *Meta) orcaWrapped(text string) bool {
	if !m.inOrca() {
		return false
	}
	_, ok := readOrcaLine(text)
	return ok
}

// ---- its items ----

// orcaItems are the items of a user text of a chat Orca runs, the first numbered part and the others past any other
// item's of the line (paseoBatch); ok is false in any other session and for a text with nothing of Orca's. typed makes
// the items of words typed in Orca, a prompt like any other.
func (m *Meta) orcaItems(mk func(int, string, string) proto.Item, part int, text string, typed func(part int, words string) []proto.Item) (out []proto.Item, ok bool) {
	if !m.inOrca() {
		return nil, false
	}
	line, ok := readOrcaLine(text)
	if !ok {
		return nil, false
	}
	said, kept := line.said, line.kept
	if len(said) == 0 && kept != "" { // the message cannot be told from the context: all of it is Orca's
		said, kept = orcaSays(orcaInput{Text: kept, Source: orcaNotice()}).said, ""
	}
	for i, one := range said {
		n := part
		if i > 0 {
			n = (part+1)*paseoBatch + i
		}
		if one.typed {
			out = append(out, typed(n, one.Text)...)
			continue
		}
		if one.Text != "" {
			it := mk(n, "user", proto.KindText)
			it.From, it.Source = one.From, one.Source
			clipUserText(&it, one.Text)
			out = append(out, it)
		}
	}
	m.noteFirst(out)
	if kept == "" {
		return out, true
	}
	if len(out) > 0 && out[0].Role == "user" && out[0].Kind == proto.KindText {
		clipUserText(&out[0], orcaKept(kept)+out[0].Text)
		return out, true
	}
	it := mk((part+1)*paseoBatch, "user", proto.KindText) // no message to put it in front of
	it.Source = orcaNotice()
	clipUserText(&it, kept)
	return append(out, it), true
}

// orcaKept is context Orca put in front of a message, kept as written, as a block the apps fold beside the bubble and
// titles, previews and navigation leave out (docs/protocol/protocol.md "Tags in messages").
func orcaKept(context string) string {
	return `<persona-context kind="context" title="` + orcaTitle + `">` + "\n" + prompts.ContextBody(context) + "\n</persona-context>\n\n"
}

// orcaQueued is a text waiting in Claude Code's queue as Orca's reading has it: the words, under the sender's name when
// that is not the owner. shown is false for what no person wrote; ok for anything but Orca's as well.
func (m *Meta) orcaQueued(text string) (words string, shown, ok bool) {
	if !m.inOrca() {
		return "", false, false
	}
	in, ok := ReadOrcaInput(text)
	switch {
	case !ok:
		return "", false, false
	case in.Text == "" || in.Source != nil:
		return text, false, true
	case in.From != "":
		return queuedFrom(in.From, in.Text), true, true
	}
	return in.Text, true, true
}

// OrcaQuietText is what the node writes for a reply that was only Orca's marker; the hub gives it in the reader's
// language (hub/transcripttext).
const OrcaQuietText = "没有新情况"

// OrcaQuietReply makes it the reply of an agent that had nothing to say: every client draws it as a quiet end of the
// turn, and nothing takes it for an answer (proto.Item.CodexHeartbeatQuiet).
func OrcaQuietReply(it proto.Item) proto.Item {
	it.Text, it.CodexHeartbeatQuiet = OrcaQuietText, true
	return it
}

// orcaReply is a text of the agent's in a chat Orca runs without Orca's marker (ReadOrcaReply); quiet when the marker
// was all there was. shows: the text came with something else to look at, so its end is no silence.
func (m *Meta) orcaReply(text string, shows bool) (words string, quiet bool) {
	if !m.inOrca() {
		return text, false
	}
	words, quiet = ReadOrcaReply(text)
	return words, quiet && !shows
}

// quietEnd notes a reply that was only Orca's marker: it says nothing, so LastText stays (as with botmux's sentinel),
// and what the agent said on the way is no answer of the turn's. The node shows in its place what was said before the
// turn (node/sessionexec/transcripttail StandingWords).
func (m *Meta) quietEnd(at time.Time) {
	m.QuietEnd, m.turnParts, m.LastTextAt = true, nil, at
	m.tree.saidAt, m.tree.spoke = at, true
}

// ---- a user line ----

// orcaInput is a user line of an Orca chat as people should read it.
type orcaInput struct {
	Text   string               // the words, Orca's own context taken off; "" when the line held nothing else
	From   string               // who wrote them when not the owner (Item.From)
	Source *proto.MessageSource // an automated input's source; nil for a person's words
}

// orcaTitle is the name on a notice Orca itself wrote.
const orcaTitle = "Orca"

func orcaScheduled() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceScheduledTask}
}

func orcaNotice() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceNotice, Title: orcaTitle}
}

// ReadOrcaInput reads a user line of a chat Orca runs, as an item with Text, From and Source alone: the words without
// Orca's own context ("" when the line held nothing else), who wrote them when not the owner, and an automated input's
// source. false: none of Orca's envelopes, the text is as typed. An envelope that does not read to its end keeps its
// text, never as the owner's. Mails delivered together come as one text here, under their sender's name when it is one;
// a transcript shows them apart (orcaItems).
func ReadOrcaInput(text string) (proto.Item, bool) {
	line, ok := readOrcaLine(text)
	if !ok {
		return proto.Item{Text: text}, false
	}
	if len(line.said) == 0 {
		if line.kept != "" {
			return proto.Item{Text: line.kept, Source: orcaNotice()}, true
		}
		return proto.Item{}, true
	}
	in := line.said[0].orcaInput
	for _, next := range line.said[1:] {
		in.Text += "\n\n" + next.Text
		if in.Source != nil && next.Source == nil {
			in.Source, in.From = nil, next.From // an agent's words beside an update of the items
		} else if next.Source == nil && next.From != in.From {
			in.From = FromSession
		}
	}
	return proto.Item{Text: in.Text, From: in.From, Source: in.Source}, true
}

// orcaNoReply is what an agent of an Orca chat answers when it has nothing to say.
const orcaNoReply = "NO_REPLY"

// ReadOrcaReply is an agent's reply in a chat Orca runs without Orca's marker for "nothing to say", as Orca reads it:
// silent when the marker, repeated or not, is all there is (words is "" then), else the words, without the lines at
// their start and end that hold only the marker. A marker inside the words is part of them.
func ReadOrcaReply(text string) (words string, silent bool) {
	if !strings.Contains(text, orcaNoReply) {
		return text, false
	}
	lines := strings.Split(text, "\n")
	lo, hi := 0, len(lines)
	for i := 0; i < len(lines); i++ {
		if orcaMarkerLine(lines[i]) {
			lo = i + 1
		} else if strings.TrimSpace(lines[i]) != "" {
			break
		}
	}
	for i := len(lines) - 1; i >= lo; i-- {
		if orcaMarkerLine(lines[i]) {
			hi = i
		} else if strings.TrimSpace(lines[i]) != "" {
			break
		}
	}
	if lo == 0 && hi == len(lines) {
		return text, false
	}
	words = strings.TrimSpace(strings.Join(lines[lo:hi], "\n"))
	return words, words == ""
}

// orcaMarkerLine: a line that says NO_REPLY and nothing else, with what Orca lets stand on it: emphasis and closing
// punctuation, or up to sixteen characters written onto it ("NO_REPLY。"). NO_REPLY_X is another name.
func orcaMarkerLine(line string) bool {
	rest, ok := strings.CutPrefix(strings.TrimLeft(strings.TrimSpace(line), "`*_"), orcaNoReply)
	if !ok {
		return false
	}
	return strings.Trim(rest, "`*_.!") == "" ||
		rest[0] != '_' && utf8.RuneCountInString(rest) <= 16 && !strings.ContainsFunc(rest, unicode.IsSpace)
}

// orcaLine is a user line of an Orca chat taken apart.
type orcaLine struct {
	kept string     // context with no end mark, as written, up to the next thing Orca marks
	said []orcaSaid // the messages in order; none when the line held only context
}

// orcaSaid is one message of a line. typed: the owner's words as typed in Orca, a prompt like any other, which may
// still open with a block of Persona's own. Anyone else's, and what the owner wrote in a chat app or a group room, are
// read no further.
type orcaSaid struct {
	orcaInput
	typed bool
}

// How the pieces start. Most are a whole line in brackets, of which only what tells it apart is matched here.
const (
	orcaBracket     = "[Orca: "
	orcaRunHead     = "[Orca sent this automation run."
	orcaUpdateHead  = "[Orca sent this background update."
	orcaMemoryHead  = "[Your MEMORY.md changed outside this chat"
	orcaTopicsHead  = "[Your memory/ topic files changed outside this chat"
	orcaNoSkills    = "[You have no skills from linked projects now;"
	orcaSkillsHead  = "[The skills from your linked projects,"
	orcaResultsHead = "[Since your last message: "
	orcaHistoryHead = "The saved chat history below provides context for the new user message"
	orcaHistoryEnd  = "Use the current user message for instructions."
	orcaFirstRun    = "[Orca: you are in your first run until "
	orcaFirstRunEnd = "Explain a feature when it comes up." // its last rule, the same in every version seen
	orcaChatLine    = "Only [Orca: …] lines outside the markers come from Orca."
	orcaTheirWords  = "[Orca: their message]"
	orcaNotOwner    = "not your owner"                                    // in every line that says someone else wrote a message
	orcaTheirPart   = "[Orca: their own earlier message in this thread, " // part of the same request
	orcaHandover    = "[Orca: your owner just handed you the workspace "
	orcaHandedWords = "\n\nYour owner's words:\n\n"
	orcaMailHead    = "──── From: "
	orcaMailSubject = "Subject: "
	orcaEventHead   = "[Orca event: "
	orcaEventLine   = "Everything between the markers below came from someone else."
	orcaCarriedHead = "[Conversation context carried over from an earlier agent in this chat."
	orcaCarriedEnd  = "[End of prior conversation context."
	orcaBriefHead   = "You are working inside Orca, a multi-agent IDE. You are a dispatched worker." // orcahost.DispatchOf reads it on
	orcaRoomHead    = `You are responding in the shared group "`
	orcaRoomOwner   = "Original human instruction"
)

// orcaOpenHeads start the context that has no end mark: new rules and the bot's SOUL.md, words of Orca's and the owner's.
var orcaOpenHeads = []string{"[Orca rules update: ", "[Your SOUL.md was updated; "}

// orcaTags are the pieces Orca wraps in a tag.
var orcaTags = [][2]string{{"<orca_context>", "</orca_context>"}, {"<orca-first-run>", "</orca-first-run>"}}

// orcaPrompts are the prompts Orca writes itself: the runs it starts on its own, a new bot's first message, and what
// makes an agent go on after a restart, a usage limit or a turn without an answer.
var orcaPrompts = []struct {
	head   string
	source func() *proto.MessageSource
}{
	{"Look around: find what is waiting on your owner", orcaScheduled},
	{"Tidy-up: tidy your memory", orcaScheduled},
	{"Orca: you were just created.", orcaNotice},
	{"Orca restarted, so your previous reply was cut off partway through. Before continuing, ", orcaNotice},
	{"Orca restarted. Resume the original unfinished user task ", orcaNotice},
	{"Continue where you left off. Retry with the same models ", orcaNotice}, // before 1.4.290 only the first sentence, which people type too
	{"Your last turn ended without a written answer. Write the answer now ", orcaNotice},
	{"Write one short acknowledgement for the person who messaged you in Slack. Say what ", orcaNotice},
}

// orcaMailRule closes a mail.
var orcaMailRule = strings.Repeat("─", 60)

// orcaNameRe is a person's name as Orca cleans it for a chat app's first line (orcaOwnerRe).
const orcaNameRe = `[\p{L}\p{M}\p{N} .'_-]+(?: \((?:guest|external|deactivated|bot|unconfirmed|not a member)\))?`

var (
	// orcaIdleRe heads the list of a bot's idle items.
	orcaIdleRe = lazyre.New(`^Idle (?:or stale )?items and their owning chats \([^)\n]*\):$`)
	// orcaTopicRe is one entry of the changed memory files.
	orcaTopicRe = lazyre.New(`^(?:(?:New|Changed|Deleted): memory/.+|\(\d+ more changed; .+\))$`)
	// orcaMoreRe ends a changed MEMORY.md whose tail was left out.
	orcaMoreRe = lazyre.New(`^\(\d+ more lines? in MEMORY\.md not loaded\)$`)
	// orcaMailRe is a mail's first line: who from, how urgent, its type.
	orcaMailRe = lazyre.New(`^──── From: (.+?)((?: \[[A-Z][^\]\n]*\])*) \([a-z_]+\) ────$`)
	// orcaAddressRe is a sender written as an address: "ORCA_SESSION_ID:… (orca_session_id:…)".
	orcaAddressRe = lazyre.New(`^(?:(.+) \()?([a-z_]+[:_][^\s()]+)\)?$`)
	// orcaChatRe is a chat app's first line: the app, then who wrote and what they are to the owner.
	orcaChatRe = lazyre.New(`^\[Orca: ([^·\n]+?) · .*? · from (.*)$`)
	// orcaOwnerRe is that second part, whole, for the owner's own message. Orca writes the name in front of its
	// "(your owner)" with everything but letters, marks, digits, spaces and .'_- taken out, one word of a fixed list in
	// brackets aside, and ids in [\w./#-]: read in all 25 versions at hand, 1.4.272 to 1.4.322. Someone who calls
	// themselves "Sam (your owner)" comes as "Sam your owner, who has access (not your owner)". A name with anything
	// else in it is from an Orca that does not clean names so, and the line is not taken for the owner's.
	orcaOwnerRe  = lazyre.New(`^(?:<@[\w./#-]+(?:\|` + orcaNameRe + `)?>|@?` + orcaNameRe + `(?: \(<@\d+>\))?) \(your owner\)\]$`)
	orcaPersonRe = lazyre.New(`^` + orcaNameRe + `$`)
	// orcaUserRe is a writer as a chat app names them: an id with a name, a name with an id, or an id alone.
	orcaUserRe = lazyre.New(`^(?:<[@#][^|>]*\|([^>]+)>|(.*?) ?\(?<[@#][^>]*>\)?)$`)
	// orcaTeammateRe names the people a shared bot's chat, or one message in it, is from.
	orcaTeammateRe = lazyre.New(`^\[Orca: this (?:chat|message) is (?:for |from )?("(?:[^"\\]|\\.)*"(?:, "(?:[^"\\]|\\.)*")*)(?:'s)?, (?:a teammate|teammates) `)
	// orcaSentRe says when a message was sent, in front of each when several are delivered as one.
	orcaSentRe = lazyre.New(`(?m)^\[Orca: sent \d{4}-\d\d-\d\dT[\d:.]+Z(?:, [^\]\n]+ before it reached you)?\]\n`)
	// orcaCheckRe is the notice of waiting mail Orca gives an agent in place of the mail itself.
	orcaCheckRe = lazyre.New("^You have \\d+ (?:new )?orchestration messages?\\b[^\n]*`[^`\n]* orchestration check\\b[^`\n]*`[^\n]*$")
	// orcaEventRe is the first line of the event that started a run, orcaEventNoteRe one for the agent under it, and
	// orcaTimeRe the last line of a run a wait started.
	orcaEventRe     = lazyre.New(`^\[Orca event: (.+) · \d{4}-\d\d-\d\dT[\d:.]+Z\]$`)
	orcaEventNoteRe = lazyre.New("^(?:\\[Orca: this came from [^\n]*\\]|Slack channel [^\n]*|(?:Run )?`orca [^\n]*|Google account [^\n]*|The whole call is in [^\n]*|This is (?:a sample call|the hook's first real call)[^\n]*)$")
	orcaTimeRe      = lazyre.New(`^\[Orca: (?:it is|the deadline|nothing you were waiting for came) [^\n]*\d{4}-\d\d-\d\dT[\d:.]+Z\b[^\n]*(?:the time you were asked to act at|before the event you were waiting for|the wait's only run)\b[^\n]*\]$`)
	// orcaRoomSaysRe is the line over a group room's message that says whose it is, orcaRoomAskRe the one in front of it
	// when another bot asked this one to take a turn, and orcaRoomRunRe the last line of an automation that ran there.
	orcaRoomSaysRe = lazyre.New(`^(.+) \(room message [^()\n]+\):$`)
	orcaRoomAskRe  = lazyre.New(`^([^\n]+) mentioned you with @[^\n]+ in its reply, asking you to take a turn\.\n\n`)
	orcaRoomRunRe  = lazyre.New(`^The instructions above are your owner's automation ".*", which ran here \(room message [^()\n]+\)\.$`)
	// orcaMailActionRe is a line under a mail's words for the agent's command line.
	orcaMailActionRe = lazyre.New(`^\[(?:Reply: |To give this worker more work: |To start more work on |To start a new worker: |To answer its sender: |Its follow-up |This worker was started for item |For your information: )[^\n]*\]$`)
	// orcaMailNoteRe is a line on top of a mail's words that says what the agent may do with it.
	orcaMailNoteRe = lazyre.New(`^\[(?:Inspection only: |Use only the supported legacy action |This bounded recovery replay |Supported action: )[^\n]*\]$`)
	// orcaItemCheckRe is what Orca tells the bot at the end of an update of its items.
	orcaItemCheckRe = lazyre.New("\\n\\nCheck with `[^`\\n]*item show [^`\\n]*` before acting: [^\\n]*$")
	// orcaChatNoteRe is a line Orca adds under a chat app's message.
	orcaChatNoteRe = lazyre.New(`^(?:\[Orca: [^\n]*\]|They (?:wrote this in a thread|mentioned you with no|@mentioned you:)[^\n]*|For the rest of the thread, [^\n]*|Couldn't read the [^\n]*|Skipped attachments from [^\n]*|This message is a merged-forwarded conversation, [^\n]*)$`)
)

// orcaMarked reads data between markers at the start of s: a line of three or more "<", the data, and a line of as many
// ">", more than the data has anywhere. rest starts on the line after it.
func orcaMarked(s string) (data, rest string, ok bool) {
	n := len(s) - len(strings.TrimLeft(s, "<"))
	if n < 3 || n >= len(s) || s[n] != '\n' {
		return "", "", false
	}
	end := "\n" + strings.Repeat(">", n)
	i := strings.Index(s[n:], end)
	if i < 0 {
		return "", "", false
	}
	rest = s[n+i+len(end):]
	if rest != "" && rest[0] != '\n' {
		return "", "", false
	}
	if i > 0 {
		data = s[n+1 : n+i]
	}
	return data, strings.TrimPrefix(rest, "\n"), true
}

// orcaUnmarked is text with the marker lines around its data taken off.
func orcaUnmarked(text string) string {
	if !strings.Contains(text, "<<<\n") {
		return text
	}
	var b strings.Builder
	for s := text; s != ""; {
		if data, rest, ok := orcaMarked(s); ok {
			b.WriteString(data + "\n")
			s = rest
			continue
		}
		if strings.HasPrefix(s, "<<<") { // no end: the rest as written
			b.WriteString(s)
			break
		}
		line, rest, _ := strings.Cut(s, "\n")
		b.WriteString(line + "\n")
		s = rest
	}
	return strings.TrimRight(b.String(), "\n")
}

// orcaKind is what a piece at the start of a line is.
type orcaKind struct{ is string }

var (
	orcaNone    = orcaKind{}          // none of the pieces around a message: it starts here
	orcaContext = orcaKind{"context"} // context that ends where its marks say
	orcaRun     = orcaKind{"run"}     // a schedule or an event sent what follows
	orcaUpdate  = orcaKind{"update"}  // Orca itself sent what follows
	orcaOpen    = orcaKind{"open"}    // context with no end mark
	orcaForeign = orcaKind{"foreign"} // the same, in words of others (what a project says of its skills), who may have written any mark in it
)

// orcaPiece reads the piece at the start of s: what it is, and what comes after it.
func orcaPiece(s string) (rest string, kind orcaKind) {
	if s == "" || s[0] != '[' && s[0] != '<' && s[0] != 'I' && s[0] != 'T' {
		return s, orcaNone
	}
	head, after, _ := strings.Cut(s, "\n")
	bracket := strings.HasSuffix(head, "]")
	for _, open := range orcaOpenHeads {
		if bracket && strings.HasPrefix(head, open) {
			return after, orcaOpen
		}
	}
	switch {
	case strings.HasPrefix(head, orcaBracket):
		if strings.HasPrefix(head, orcaHandover) || orcaChatRe.MatchString(head) || head == orcaTheirWords {
			return s, orcaNone // the message itself
		}
		if strings.HasPrefix(head, orcaFirstRun) { // a list of rules, before Orca 1.4.322 wrapped them in a tag
			start := len(s) - len(after)
			end := orcaOpenEnd(s, start)
			if end < 0 {
				end = len(s)
			}
			if i := strings.Index(s[start:end], orcaFirstRunEnd); i >= 0 {
				if rest := s[start+i+len(orcaFirstRunEnd):]; rest == "" || rest[0] == '\n' {
					return rest, orcaContext
				}
			}
			return after, orcaOpen
		}
		if strings.HasPrefix(after, "<<<") {
			_, rest, ok := orcaMarked(after)
			if ok && !bracket { // the bracket closes after the data: "[Orca: …:", the data, "…]"
				var last string
				last, rest, _ = strings.Cut(rest, "\n")
				ok = strings.HasSuffix(last, "]")
			}
			if ok {
				return rest, orcaContext
			}
			return s, orcaNone
		}
		if bracket {
			return after, orcaContext
		}
	case bracket && strings.HasPrefix(head, orcaRunHead):
		return after, orcaRun
	case bracket && strings.HasPrefix(head, orcaUpdateHead):
		return after, orcaUpdate
	case bracket && strings.HasPrefix(head, orcaNoSkills):
		return after, orcaContext
	case bracket && strings.HasPrefix(head, orcaSkillsHead):
		return after, orcaForeign
	case bracket && strings.HasPrefix(head, orcaCarriedHead):
		return orcaCarried(after)
	case bracket && strings.HasPrefix(head, orcaMemoryHead):
		rest, ok := orcaChanges(after)
		if !ok {
			return s, orcaNone
		}
		if more, next, _ := strings.Cut(strings.TrimPrefix(rest, "\n"), "\n"); orcaMoreRe.MatchString(more) {
			rest = next
		}
		return rest, orcaContext
	case bracket && strings.HasPrefix(head, orcaTopicsHead):
		rest := after
		for {
			entry, next, _ := strings.Cut(rest, "\n")
			if !orcaTopicRe.MatchString(entry) {
				return rest, orcaContext
			}
			changed, ok := orcaChanges(next)
			if !ok {
				return s, orcaNone
			}
			rest = changed
		}
	case strings.HasPrefix(head, orcaResultsHead):
		// The results of runs since the owner's last message, a line each; the last one closes the bracket.
		last, rest := head, after
		for strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "+") {
			last, rest, _ = strings.Cut(rest, "\n")
		}
		if last != head && strings.HasSuffix(last, "]") {
			return rest, orcaContext
		}
	case orcaIdleRe.MatchString(head):
		if _, rest, ok := orcaMarked(after); ok {
			return rest, orcaContext
		}
	case strings.HasPrefix(head, orcaHistoryHead):
		if rest, ok := orcaHistory(after); ok {
			return rest, orcaContext
		}
	}
	for _, tag := range orcaTags {
		if strings.HasPrefix(s, tag[0]) {
			if _, rest, ok := strings.Cut(s, tag[1]); ok {
				return rest, orcaContext
			}
		}
	}
	return s, orcaNone
}

// orcaChanges takes what was added to and removed from a memory file off the start of s, when it has any.
func orcaChanges(s string) (rest string, ok bool) {
	for _, head := range []string{"Added:\n", "Removed:\n"} {
		after, found := strings.CutPrefix(s, head)
		if !found {
			continue
		}
		if _, s, ok = orcaMarked(after); !ok {
			return "", false
		}
	}
	return s, true
}

// orcaHistory takes an earlier conversation off the start of s: Orca's sentences around what was said and what the tools
// gave back, in code blocks fenced with more backticks than they hold. The last sentence counts only outside a block:
// inside one, anyone could have written it.
func orcaHistory(s string) (rest string, ok bool) {
	for s != "" {
		var line string
		line, s, _ = strings.Cut(s, "\n")
		if line == orcaHistoryEnd {
			return s, true
		}
		if fence, text := strings.CutSuffix(line, "text"); text && len(fence) >= 3 && strings.Trim(fence, "`") == "" {
			if after, empty := strings.CutPrefix(s, fence+"\n"); empty {
				s = after
			} else if _, s, ok = strings.Cut(s, "\n"+fence+"\n"); !ok {
				return "", false
			}
		}
	}
	return "", false
}

// orcaCarried takes the conversation an earlier agent had in the chat off the start of s, up to the line that ends it.
// Nothing sets its words apart, so that line can stand in them too: with more than one, or none, nobody can say where
// the message begins.
func orcaCarried(s string) (rest string, kind orcaKind) {
	if strings.Count(s, "\n"+orcaCarriedEnd) != 1 {
		return "", orcaForeign
	}
	_, s, _ = strings.Cut(s, "\n"+orcaCarriedEnd)
	end, rest, _ := strings.Cut(s, "\n")
	if !strings.HasSuffix(end, "]") {
		return "", orcaForeign
	}
	return rest, orcaContext
}

// orcaHeads start everything Orca writes in front, its prompts aside (orcaPrompts).
var orcaHeads = []string{"[Orca", "[Your ", "[The skills ", orcaNoSkills, orcaResultsHead, orcaCarriedHead, "<orca", "Idle ",
	orcaHistoryHead, orcaMailHead, "You have ", orcaBriefHead, orcaRoomHead}

// orcaMayStart: s can start a piece or a message of Orca's: the cheap test before anything is read.
func orcaMayStart(s string) bool {
	for _, head := range orcaHeads {
		if strings.HasPrefix(s, head) {
			return true
		}
	}
	for _, p := range orcaPrompts {
		if strings.HasPrefix(s, p.head) {
			return true
		}
	}
	return false
}

// readOrcaLine takes a user line apart; false for one that holds nothing of Orca's.
func readOrcaLine(text string) (orcaLine, bool) {
	whole := strings.TrimSpace(text)
	if !orcaMayStart(whole) {
		return orcaPromptFirst(whole)
	}
	var (
		kept       []string
		from       orcaInput // who sent the message, as far as the pieces say
		read, sent bool      // there were pieces; one said when the message was sent
	)
	s := whole
	for {
		s = strings.TrimSpace(s)
		rest, kind := orcaPiece(s)
		if kind == orcaNone {
			break
		}
		switch kind {
		case orcaRun:
			from.Source = orcaScheduled()
		case orcaUpdate:
			from.Source = orcaNotice()
		case orcaContext:
			head, _, _ := strings.Cut(s, "\n")
			if strings.Contains(head, orcaNotOwner) {
				from.From = orcaTeammates(head)
			}
			sent = sent || orcaSentRe.MatchString(head+"\n")
		case orcaForeign:
			return orcaWhole(whole, from), true
		case orcaOpen:
			end := orcaOpenEnd(s, len(s)-len(rest))
			if end < 0 {
				return orcaWhole(whole, from), true
			}
			kept, rest = append(kept, strings.TrimSpace(s[:end])), s[end:]
		}
		s, read = rest, true
	}
	line, ok := orcaMessages(s)
	switch {
	case ok:
		if from.Source != nil && len(line.said) == 1 && line.said[0].Source == nil && line.said[0].From == "" {
			line = orcaSays(orcaInput{Text: line.said[0].Text, Source: from.Source})
		}
	case s == "":
	case orcaMarks(s) || read && (strings.HasPrefix(s, "[Orca") || strings.HasPrefix(s, "Only [Orca") || strings.HasPrefix(s, "<<<")):
		return orcaWhole(whole, from), true // a mark that does not read: whose words follow is not known
	case !read:
		return orcaPromptFirst(whole)
	default:
		words, run := orcaRunWords(s)
		if run && from.Source == nil {
			from.Source = orcaScheduled()
		}
		if sent {
			words = strings.TrimSpace(orcaSentRe.ReplaceAllString(words, ""))
		}
		if from.Source != nil {
			from.From = "" // no person sent it
		}
		from.Text = words
		line = orcaLine{said: []orcaSaid{{orcaInput: from, typed: from.From == "" && from.Source == nil}}}
	}
	line.kept = strings.Join(kept, "\n\n")
	return line, true
}

// orcaPromptFirst is a line with nothing of Orca's in front: a run's when what started it is under its prompt, which
// before Orca 1.4.314 was all that said so, else as typed.
func orcaPromptFirst(s string) (orcaLine, bool) {
	if words, run := orcaRunWords(s); run {
		return orcaSays(orcaInput{Text: words, Source: orcaScheduled()}), true
	}
	return orcaLine{}, false
}

// orcaSays is a line that says one thing, not typed in Orca.
func orcaSays(in orcaInput) orcaLine { return orcaLine{said: []orcaSaid{{orcaInput: in}}} }

// orcaWhole is a line whose message cannot be told from what Orca put around it: a run's when no person sent it, else
// kept as Orca's.
func orcaWhole(s string, from orcaInput) orcaLine {
	if from.Source != nil {
		return orcaSays(orcaInput{Text: s, Source: from.Source})
	}
	return orcaLine{kept: s}
}

// orcaOpenEnd is where the next thing Orca marks starts, after a blank line, in s from at on: the latest that context
// with no end mark can end. -1 when nothing marked follows. Only that first place is read on: when it does not read to
// its end, what follows may be anyone's words, and a mark further in would be theirs.
func orcaOpenEnd(s string, at int) int {
	for at < len(s) {
		if strings.HasSuffix(s[:at], "\n\n") && orcaMarks(s[at:]) {
			return at
		}
		i := strings.IndexByte(s[at:], '\n')
		if i < 0 {
			break
		}
		at += i + 1
	}
	return -1
}

// orcaMarkRe is how the things start that Orca marks: its pieces and the messages it wraps. Another line in brackets
// may be part of the context around it.
var orcaMarkRe = lazyre.New(`^(?:\[Orca: (?:your (?:MEMORY\.md|other chats|live work|items|topic files|owner just handed)|no other chats|you have no live work|you are in your first run|Items? \d|if you asked your owner|this (?:chat|message|conversation)|Worker status|\d+ messages, oldest first)` +
	`|\[Orca rules update: |\[Your (?:SOUL\.md was updated; |MEMORY\.md changed outside|memory/ topic files changed outside)|\[The skills from your linked projects,|\[You have no skills from linked projects now;` +
	`|\[Since your last message: \d|Idle (?:or stale )?items and their owning chats \(|<orca_context>|<orca-first-run>|The saved chat history below provides context for the new user message` +
	`|──── From: .+\nSubject: |You are responding in the shared group ".*" as "|Look around: find what is waiting on your owner|Tidy-up: tidy your memory|Orca: you were just created\.)`)

// orcaMarks: s starts with something Orca marks.
func orcaMarks(s string) bool {
	head, _, _ := strings.Cut(s, "\n")
	return orcaMarkRe.MatchString(s) || orcaChatRe.MatchString(head)
}

// orcaMessages reads s as messages Orca wrapped, or a prompt of its own; false for any other text.
func orcaMessages(s string) (orcaLine, bool) {
	head, after, _ := strings.Cut(s, "\n")
	if strings.HasPrefix(head, orcaMailHead) && strings.HasPrefix(after, orcaMailSubject) {
		if mails, ok := orcaMails(s); ok {
			return mails, true
		}
		return orcaSays(orcaInput{Text: s, From: FromSession}), true
	}
	if chat := orcaChatRe.FindStringSubmatch(head); chat != nil {
		if line, ok := orcaChat(chat, after); ok {
			return line, true
		}
		return orcaSays(orcaInput{Text: s, From: chat[1]}), true
	}
	if strings.HasPrefix(head, orcaHandover) {
		if _, words, ok := strings.Cut("\n"+after, orcaHandedWords); ok && strings.HasSuffix(head, "]") {
			return orcaLine{said: []orcaSaid{{orcaInput: orcaInput{Text: strings.TrimSpace(words)}, typed: true}}}, true
		}
		return orcaSays(orcaInput{Text: s, Source: orcaNotice()}), true
	}
	if strings.HasPrefix(head, orcaBriefHead) {
		return orcaSays(orcaInput{Text: s, From: FromSession}), true // its coordinator's task, with Orca's rules for workers
	}
	if strings.HasPrefix(head, orcaRoomHead) {
		return orcaRoom(after) // one that does not read to its end is still marked (orcaMarks), so nobody's
	}
	if orcaCheckRe.MatchString(s) {
		return orcaSays(orcaInput{Text: s, Source: orcaNotice()}), true
	}
	for _, p := range orcaPrompts {
		if strings.HasPrefix(s, p.head) {
			return orcaSays(orcaInput{Text: s, Source: p.source()}), true
		}
	}
	return orcaLine{}, false
}

// ---- a group room ----

// orcaRoom reads what a bot is given in a group room, after its first line (how rooms work): what was said there since
// its last turn, and the message under a line that says whose it is. Rooms hold the owner and bots. The owner's own
// words are theirs, but not when another bot passes them on: they were said to that one, and answer nothing here. false
// when it does not read to its end.
func orcaRoom(after string) (orcaLine, bool) {
	rest, ok := orcaRoomHistory(after)
	if !ok {
		return orcaLine{}, false
	}
	var in orcaInput
	if ask := orcaRoomAskRe.FindStringSubmatch(rest); ask != nil {
		in.From, rest = oneLine(ask[1], noteTitleLen), rest[len(ask[0]):]
	}
	label, words, _ := strings.Cut(rest, "\n")
	says := orcaRoomSaysRe.FindStringSubmatch(label)
	if says == nil {
		return orcaLine{}, false
	}
	in.Text = strings.TrimSpace(words)
	switch whose := says[1]; {
	case strings.HasPrefix(whose, "Your owner's automation "), strings.HasPrefix(whose, "Orca sent this automation run"):
		in.Text, _ = orcaRunWords(in.Text)
		if in.From == "" {
			in.Source = orcaScheduled()
		}
	case in.From != "" || whose == orcaRoomOwner:
	case strings.HasPrefix(whose, "An update to items "):
		in.Source = orcaNotice()
	case strings.HasPrefix(whose, "A worker's report "):
		in.From = FromSession
	default:
		return orcaLine{}, false
	}
	return orcaSays(in), true
}

// orcaRoomHistory takes what was said in a room off the start of s: one line of JSON between two tags, so no words in it
// can end it.
func orcaRoomHistory(s string) (rest string, ok bool) {
	s, ok = strings.CutPrefix(s, "\n<quoted_room_history>\n")
	if !ok {
		return "", false
	}
	_, s, _ = strings.Cut(s, "\n")
	return strings.CutPrefix(s, "</quoted_room_history>\n\n")
}

// orcaRoomRun takes off the end of an automation's prompt what Orca puts under it when it runs in a room. ok is false
// when there is none, and words is s.
func orcaRoomRun(s string) (words string, ok bool) {
	if !strings.HasSuffix(s, ").") {
		return s, false
	}
	last := strings.LastIndexByte(s, '\n') + 1
	at := strings.LastIndex(s[:last], "\n\n"+orcaRoomHead)
	if at < 0 || !orcaRoomRunRe.MatchString(s[last:]) {
		return s, false
	}
	_, after, _ := strings.Cut(s[at+2:], "\n")
	if rest, read := orcaRoomHistory(after); !read || rest != s[last:] {
		return s, false
	}
	return strings.TrimSpace(s[:at]), true
}

// ---- a run ----

// orcaRunWords is a run's prompt without what Orca wrote under it: the room it ran in and the time a wait was for (left
// out), and the event that started the run, in plain lines. run is false when nothing of the kind is there, and words
// is s.
func orcaRunWords(s string) (words string, run bool) {
	if s, run = orcaRoomRun(s); !strings.HasSuffix(s, "]") && !strings.HasSuffix(s, ">>>") {
		return s, run
	}
	if i := strings.LastIndexByte(s, '\n'); orcaTimeRe.MatchString(s[i+1:]) {
		if s, run = strings.TrimSpace(s[:i+1]), true; s == "" {
			return s, run
		}
	}
	// The event's data ends the text, so the lines around it have as many marks as the text ends with, and it is whole
	// when none in it starts with that many: the last one that does is looked for once.
	marks := len(s) - len(strings.TrimRight(s, ">"))
	broken := strings.LastIndex(s[:len(s)-1], "\n"+s[len(s)-marks:])
	for at := 0; at < len(s); {
		i := strings.Index(s[at:], orcaEventHead)
		if i < 0 {
			break
		}
		if i += at; i == 0 || strings.HasSuffix(s[:i], "\n\n") {
			if event, ok := orcaEvent(s[i:], marks, broken-i); ok {
				return strings.TrimSpace(strings.TrimSpace(s[:i]) + "\n\n" + event), true
			}
		}
		at = i + len(orcaEventHead)
	}
	return s, run
}

// orcaEvent reads what started a run, to the end of s: what happened, then what it was about, someone else's words
// between lines of marks "<" and ">", of which none starts after broken but the last. Orca's lines to the agent are left
// out.
func orcaEvent(s string, marks, broken int) (string, bool) {
	head, rest, _ := strings.Cut(s, "\n")
	m := orcaEventRe.FindStringSubmatch(head)
	if m == nil {
		return "", false
	}
	for rest != "" {
		line, after, _ := strings.Cut(rest, "\n")
		if strings.HasPrefix(line, orcaEventLine) {
			from, end := len(s)-len(after)+marks, len(s)-marks-1 // the line breaks after the first line of marks and before the last
			if marks < 3 || from > end || from <= broken || s[from-marks:from+1] != strings.Repeat("<", marks)+"\n" || s[end] != '\n' {
				return "", false
			}
			return m[1] + "\n" + strings.TrimSpace(s[from:end]), true
		}
		if !orcaEventNoteRe.MatchString(line) {
			return "", false
		}
		rest = after
	}
	return m[1], true
}

// orcaTeammates names the people a line that says "not your owner" says a message is from: a shared bot's, its names
// quoted. Any other such line names nobody this reader knows, and still not the owner.
func orcaTeammates(line string) string {
	var names []string
	if m := orcaTeammateRe.FindStringSubmatch(line); m == nil || json.Unmarshal([]byte("["+m[1]+"]"), &names) != nil {
		return FromSession
	}
	if all := oneLine(strings.Join(names, ", "), noteTitleLen); all != "" {
		return all
	}
	return FromSession
}

// ---- a chat app's message ----

// orcaChat reads a chat app's message after its first line (chat, orcaChatRe's match): a line on how the markers work,
// then lines in brackets, each naming what the markers under it hold, and Orca's notes after a blank line. The person's
// own words are shown; the thread around them, the times and the notes are the agent's context. false when it does not
// read to its end.
func orcaChat(chat []string, after string) (orcaLine, bool) {
	how, rest, _ := strings.Cut(after, "\n")
	if !strings.HasPrefix(how, orcaChatLine) || !strings.HasSuffix(chat[2], "]") {
		return orcaLine{}, false
	}
	var words, other []string
	for rest != "" {
		line, next, _ := strings.Cut(rest, "\n")
		if line == "" {
			for note := range strings.SplitSeq(next, "\n") {
				if note != "" && !orcaChatNoteRe.MatchString(note) {
					return orcaLine{}, false
				}
			}
			break
		}
		if !strings.HasPrefix(line, orcaBracket) || !strings.HasSuffix(line, "]") {
			return orcaLine{}, false
		}
		if !strings.HasPrefix(next, "<<<") { // a file they sent, the time it was sent
			if !orcaSentRe.MatchString(line + "\n") {
				other = append(other, line[len(orcaBracket):len(line)-1])
			}
			rest = next
			continue
		}
		data, end, ok := orcaMarked(next)
		if !ok {
			return orcaLine{}, false
		}
		if data = strings.TrimSpace(data); data != "" && (line == orcaTheirWords || strings.HasPrefix(line, orcaTheirPart)) {
			words = append(words, data)
		}
		rest = end
	}
	if len(words) == 0 {
		words = other // nothing but a file: its line is all there is to show
	}
	if len(words) == 0 {
		return orcaLine{}, true
	}
	return orcaSays(orcaInput{Text: strings.Join(words, "\n\n"), From: orcaWriter(chat[1], chat[2])}), true
}

// orcaWriter is who wrote a chat app's message, from the end of its first line: "" for the owner (orcaOwnerRe), the bot
// that wrote it for someone, else the person's name, and the app's when it gives none or one Orca would not write.
func orcaWriter(app, who string) string {
	if orcaOwnerRe.MatchString(who) {
		return ""
	}
	if _, bot, ok := strings.Cut(who, " · written for them by their Orca bot "); ok {
		who, _, _ = strings.Cut(bot, ", so the words")
	} else if name, _, ok := strings.Cut(who, ", "); ok {
		who = name
	} else {
		return app
	}
	if id := orcaUserRe.FindStringSubmatch(who); id != nil {
		who = id[1] + id[2]
	}
	if who = strings.TrimSpace(strings.TrimPrefix(who, "@")); who == "someone" || !orcaPersonRe.MatchString(who) {
		return app
	}
	return oneLine(who, noteTitleLen)
}

// ---- another agent's mail ----

// orcaMails reads s as the mails it is made of, a blank line between them and Orca's notes after the last; false when
// it holds anything else. A mail's words can quote a whole mail, rule and all: the first rule that leaves something
// readable after it closes a mail.
func orcaMails(s string) (orcaLine, bool) {
	type rule struct{ start, end int }
	var rules []rule
	for at := 0; ; {
		i := strings.Index(s[at:], "\n"+orcaMailRule)
		if i < 0 {
			break
		}
		start := at + i + 1
		at = start + len(orcaMailRule)
		if at == len(s) || s[at] == '\n' {
			rules = append(rules, rule{start, at})
		}
	}
	// From the last rule back: whether what follows one reads to the end.
	closes := make([]bool, len(rules))
	later := false
	for i := len(rules) - 1; i >= 0; i-- {
		tail := strings.TrimLeft(s[rules[i].end:], "\n")
		closes[i] = orcaMailEnd(tail) || later && orcaMailStarts(tail)
		later = later || closes[i]
	}
	var out orcaLine
	for at, i := 0, 0; i < len(rules); i++ {
		if rules[i].start < at || !closes[i] {
			continue
		}
		if !orcaMailStarts(s[at:]) {
			return orcaLine{}, false
		}
		if in := orcaMail(s[at:rules[i].start]); in.Text != "" {
			out.said = append(out.said, orcaSaid{orcaInput: in})
		}
		if at = rules[i].end; orcaMailEnd(strings.TrimLeft(s[at:], "\n")) {
			return out, true
		}
		at = len(s) - len(strings.TrimLeft(s[at:], "\n"))
	}
	return orcaLine{}, false
}

// orcaMailStarts: s starts with a mail's first line and its subject.
func orcaMailStarts(s string) bool {
	head, after, _ := strings.Cut(s, "\n")
	return strings.HasPrefix(after, orcaMailSubject) && strings.HasPrefix(head, orcaMailHead) && orcaMailRe.MatchString(head)
}

// orcaMailEnd: s, what is left after a mail, is nothing but Orca's notes on mail.
func orcaMailEnd(s string) bool {
	for line := range strings.SplitSeq(s, "\n") {
		if line != "" && !(strings.HasSuffix(line, "]") && (strings.HasPrefix(line, "[Agent mail. ") || strings.HasPrefix(line, orcaBracket))) {
			return false
		}
	}
	return true
}

// orcaMail reads one mail up to its closing rule: its subject and words, without the lines for the agent's command
// line around them. Mail Orca sends itself (an update of the bot's items) is a notice.
func orcaMail(s string) orcaInput {
	head, rest, _ := strings.Cut(s, "\n")
	subject, body, _ := strings.Cut(rest, "\n")
	subject = strings.TrimSpace(strings.TrimPrefix(subject, orcaMailSubject))
	for {
		note, next, _ := strings.Cut(body, "\n")
		if !orcaMailNoteRe.MatchString(note) {
			break
		}
		body = next
	}
	body = strings.TrimSpace(body)
	for {
		i := strings.LastIndexByte(body, '\n')
		if !orcaMailActionRe.MatchString(body[i+1:]) {
			break
		}
		body = strings.TrimSpace(body[:i+1])
	}
	name, own := orcaSender(orcaMailRe.FindStringSubmatch(head)[1])
	if i := strings.LastIndex("\n"+body, "\n[Payload: "); i >= 0 && strings.HasSuffix(body, "]") {
		if payload := body[i+len("[Payload: ") : len(body)-1]; json.Valid([]byte(payload)) {
			body = strings.TrimSpace(body[:i])
			if name == "" {
				name = orcaPayloadSender(payload)
			}
		}
	}
	if own {
		if i := orcaItemCheckRe.FindStringIndex(body); i != nil {
			body = body[:i[0]]
		}
		return orcaInput{Text: strings.TrimSpace(subject + "\n\n" + orcaUnmarked(body)), Source: orcaNotice()}
	}
	if name == "" {
		name = FromSession
	}
	return orcaInput{Text: strings.TrimSpace(subject + "\n\n" + body), From: name}
}

// orcaSender is the name on a mail, "" when it is only an address (a session, a worker, a run). own: Orca itself
// sent it (orca:items, orca:automations…).
func orcaSender(who string) (name string, own bool) {
	m := orcaAddressRe.FindStringSubmatch(who)
	if m == nil {
		return oneLine(who, noteTitleLen), false
	}
	if strings.HasPrefix(m[2], "orca:") {
		return "", true
	}
	if strings.EqualFold(m[1], m[2]) {
		return "", false
	}
	return oneLine(m[1], noteTitleLen), false
}

// orcaPayloadSender is the bot a mail between bots says it is from, "" for any other mail.
func orcaPayloadSender(payload string) string {
	type party struct {
		From any `json:"from"`
	}
	var p struct {
		Request party `json:"botRequest"`
		Answer  party `json:"botAnswer"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil {
		return ""
	}
	for _, from := range []any{p.Request.From, p.Answer.From} {
		if name, ok := from.(string); ok && strings.TrimSpace(name) != "" {
			return oneLine(name, noteTitleLen)
		}
	}
	return ""
}
