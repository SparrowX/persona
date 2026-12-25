package orcahost

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A bot answers with Orca's marker alone when it has nothing to say. That is no result to read, so a chat's row says so,
// with what the agent said before that turn in its place (docs/integrations/orca.md "A quiet end"). For a chat with a
// transcript here the node reads both there. Orca's list does not tell: after such a turn its row has no words, or older
// ones. So for the other chats the bridge reads them off the journal's end, once each time the chat comes to rest.

// chatEnd is how a chat came to rest.
type chatEnd struct {
	quiet bool // the agent's latest turn ended with nothing to say
	// With a quiet end, what the agent said last outside such turns, whatever it said on the way in one, and when; empty
	// when nothing is known from before.
	said string
	at   time.Time
	// answered: the owner wrote to the agent since then, so a question in said is no longer open.
	answered bool
}

// chatPart is what a row says of how the chat came to rest.
type chatPart struct{ is uint8 }

var (
	partOther   = chatPart{}
	partWords   = chatPart{1} // the agent says something
	partQuiet   = chatPart{2} // the agent says that it has nothing to say
	partTurn    = chatPart{3} // a turn began here, and is over
	partGoesOn  = chatPart{4} // a turn began here, and goes on
	partMessage = chatPart{5} // someone wrote to the agent
	partCommand = chatPart{6} // a command ran in the chat, no message to the agent
	partReplied = chatPart{7} // a reply was finished here, and the agent went on in the same turn
)

func partOf(row orcart.JournalItem) (part chatPart, words string) {
	switch body := row.Body; {
	case body.Kind == journalwire.KindTurn && body.State == journalwire.CallRunning:
		return partGoesOn, ""
	case body.Kind == journalwire.KindTurn:
		return partTurn, ""
	case body.Frame != nil && body.Frame.Provider == journalwire.FrameOrca && body.Frame.Event == journalwire.FrameReplyEnd:
		return partReplied, ""
	case body.Kind != journalwire.KindMessage:
		return partOther, ""
	case body.Role == journalwire.RoleUser && body.Command != nil:
		return partCommand, ""
	case body.Role == journalwire.RoleUser && onlyResults(body):
		return partOther, ""
	case body.Role == journalwire.RoleUser:
		return partMessage, ""
	case body.Role == journalwire.RoleAssistant:
		words, quiet := replyWords(body)
		if quiet {
			return partQuiet, ""
		}
		if words != "" {
			return partWords, words
		}
	}
	return partOther, ""
}

// onlyResults: a user row that holds what tools gave back, as older rows do, and is no message of anyone's.
func onlyResults(body orcart.JournalBody) bool {
	return len(body.Blocks) > 0 && !slices.ContainsFunc(body.Blocks, func(b orcart.JournalBlock) bool { return b.Type != journalwire.BlockToolResult })
}

// endOf reads how a chat came to rest off its newest rows, oldest first. sure is false when rows before them could still
// say otherwise. A turn's last words decide: only one that ended on the marker was quiet. A turn without a word is none
// that ended quietly, unless it was a command's (Orca compacts a chat at rest by itself), or has only begun.
func endOf(rows []orcart.JournalItem) (end chatEnd, sure bool) {
	spoke := false    // what stands behind in this turn came before its last words
	wordless := false // the turn just passed was over without a word
	begun := false    // the row before is the message a turn began with
	for _, row := range slices.Backward(rows) {
		part, words := partOf(row)
		if part == partOther {
			continue
		}
		if wordless {
			if part != partCommand {
				return chatEnd{}, true
			}
			wordless = false
		}
		switch part {
		case partQuiet, partWords:
			begun = false
			switch {
			case spoke:
			case part == partQuiet:
				end.quiet, spoke = true, true
			case !end.quiet:
				return chatEnd{}, true
			default:
				end.said, end.at = words, time.UnixMilli(row.ObservedAt).UTC()
				return end, true
			}
		case partTurn, partGoesOn:
			wordless = part == partTurn && !end.quiet && !spoke
			spoke, begun = false, true
		case partMessage:
			if !end.quiet && !begun { // an Orca that writes no turns
				return chatEnd{}, true
			}
			end.answered = end.answered || fromOwner(row.Body)
			spoke, begun = false, false
		default:
			spoke, begun = false, false
		}
	}
	return end, false
}

// end reads how the chat came to rest back from the journal's end, as far as it takes to tell. Unlike back, it skips
// building items for tool calls and diffs along the way.
func (j *chatJournal) end(ctx context.Context) (chatEnd, error) {
	var rows []orcart.JournalItem
	direction, place, size := "tail", int64(0), journalNear
	for {
		page, err := j.read(ctx, direction, place, size)
		if err != nil {
			return chatEnd{}, err
		}
		rows = append(ownRows(page.Items), rows...)
		end, sure := endOf(rows)
		first := firstPlace(page)
		if sure || !page.HasOlder || first == 0 || place > 0 && first >= place || len(rows) >= backRows {
			return end, nil
		}
		direction, place, size = "before", first, min(2*size, journalRows)
	}
}

// restEnd is what the bridge read of a chat at rest: at which revision of its row, and whether the journal could be read.
type restEnd struct {
	chatEnd
	rev    int64
	read   bool
	readAt time.Time
}

// putEnd puts a quiet end on the row of a chat at rest whose content is the journal. What the agent asked before it still
// stands, as long as the owner did not write since.
func (b *Bridge) putEnd(ctx context.Context, c orcaChat, row *orcawire.SessionRow) {
	if row.Transcript != "" || row.Status != proto.StatusDone && row.Status != proto.StatusIdle {
		return
	}
	rest, ok := b.rests[c.orca]
	if !ok || rest.rev != c.rev || !rest.read && time.Since(rest.readAt) >= orcaHeadRetry {
		end, err := (&chatJournal{c: b.c, orca: c.orca}).end(ctx)
		if err != nil && ctx.Err() == nil {
			b.logf("orca bridge: how %s ended: %v", c.orca, err)
		}
		rest = restEnd{chatEnd: end, rev: c.rev, read: err == nil, readAt: time.Now()}
		b.rests[c.orca] = rest
	}
	if !rest.quiet {
		return
	}
	row.QuietEnd, row.SaidAt, row.AsksRead = true, rest.at, true
	if rest.said != "" {
		row.LastText = b.local.Preview(rest.said)
	}
	if !rest.answered {
		row.Asks = closeout.AskOf(rest.said)
	}
}
