package orcahost

import (
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// userWords writes one text of a user row under who wrote it; one that held only Orca's own context makes no item. A
// command run for the chat is no message: a /compact is the notice it is in a transcript, and one Orca ran on its own in a
// quiet chat shows as the compaction it made.
func (w *itemWriter) userWords(body orcart.JournalBody, text string) {
	if c := body.Command; c != nil {
		switch {
		case c.Idle:
			return
		case c.Name == "compact":
			w.notice(transcript.CompactNotice)
			return
		}
	}
	if in := rowInput(body, text); in.Text != "" {
		w.add(proto.Item{Role: "user", Kind: proto.KindText, Text: in.Text, From: in.From, Source: in.Source})
	}
}

// rowInput is one text of a user row as people should read it, and who wrote it. Orca says who on the row (rowWriter),
// and in the text, where another agent's mail, a run or a chat app's message comes in words of Orca's own
// (transcript.ReadOrcaInput takes them off). Either is enough: the words are the owner's only when both leave them so.
// Of two that name someone else the row's stands, as it is a field and no wording, unless all it says is that it was
// not the owner.
func rowInput(body orcart.JournalBody, text string) proto.Item {
	in, _ := transcript.ReadOrcaInput(text)
	from, source := rowWriter(body)
	known := in.From != "" || in.Source != nil
	switch {
	case source != nil && (source.Kind == proto.SourceScheduledTask || !known):
		in.From, in.Source = "", source
	case from != "" && (from != transcript.FromSession || !known):
		in.From, in.Source = from, nil
	}
	return in
}

// fromOwner: a user row is a message the owner wrote, a picture without words included. One that held only Orca's
// context is nobody's.
func fromOwner(body orcart.JournalBody) bool {
	for _, b := range body.Blocks {
		if b.Type != journalwire.BlockText || strings.TrimSpace(b.Text) == "" {
			continue
		}
		if in := rowInput(body, b.Text); in.Text == "" || in.From != "" || in.Source != nil {
			return false
		}
	}
	from, source := rowWriter(body)
	return from == "" && source == nil
}

// replyWords is what a message of the agent's says, without Orca's marker for "nothing to say" (transcript.ReadOrcaReply)
// and with inline pages separated as in transcripts (transcript.OrcaVisuals): words when it has any, else the pages'
// names. quiet: the marker is all there is to the message, a picture, page or anything else beside it included.
func replyWords(body orcart.JournalBody) (words string, quiet bool) {
	var parts []string
	marked, more := false, false
	for _, b := range body.Blocks {
		if b.Type != journalwire.BlockText {
			more = true
			continue
		}
		part, pages := transcript.OrcaVisuals(b.Text)
		part, silent := transcript.ReadOrcaReply(part)
		marked = marked || silent && len(pages) == 0
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		} else if len(pages) > 0 {
			parts = append(parts, visualNames(pages))
		}
	}
	return strings.Join(parts, "\n\n"), marked && len(parts) == 0 && !more
}

// visualNames is what a reader of plain words is told of a reply's pages: each page's title, else its file name.
func visualNames(pages []transcript.VisualizationRef) string {
	names := make([]string, len(pages))
	for i, page := range pages {
		names[i] = firstOf(page.Title, page.Path)
	}
	return strings.Join(names, ", ")
}

// rowWriter is who wrote a user row when the owner did not, as Orca marks the row itself: a scheduled task's run, another
// agent, someone in a chat app, or Orca itself (a bot's first prompt, and any origin it adds later). Both are empty for
// the owner's own words, which a chat app can carry too. A marked row is never the owner's, however its words read: a
// line that passes for the owner's can answer an Agent's question and settle a decision
// (docs/assistant/owner-utterances.md). Orca's typedBy says nothing here: it has what Persona sends down as an agent's, and
// a computer of the owner's that is signed in to another Orca account as not their own.
func rowWriter(body orcart.JournalBody) (from string, source *proto.MessageSource) {
	switch {
	case body.AutomationRun != nil || body.Origin == journalwire.OriginAutomation:
		source = &proto.MessageSource{Kind: proto.SourceScheduledTask}
		if run := body.AutomationRun; run != nil {
			source.Title = firstLine(run.Automation.Name)
		}
		return "", source
	case body.From != nil:
		name := ""
		for i, sender := range body.From.Senders {
			if i > 0 && sender.Name != name {
				name = "" // several, in one text
				break
			}
			name = sender.Name
		}
		return firstOf(firstLine(name), transcript.FromSession), nil
	case body.Asker != nil && body.Asker.Role == journalwire.AskerOwner:
		return "", nil
	case body.Asker != nil:
		return firstOf(firstLine(body.Asker.Name), transcript.FromSession), nil
	case body.Origin == journalwire.OriginConnector:
		return transcript.FromSession, nil
	case body.Origin != "":
		return "", &proto.MessageSource{Kind: proto.SourceNotice, Title: proto.EngineNames[proto.EngineOrca]}
	}
	return "", nil
}
