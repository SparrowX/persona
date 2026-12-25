package safetyrefusal

import (
	"context"
	"maps"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrWaits is a direct send the gate stopped. Nothing was sent, so its caller queues the message.
var ErrWaits = rpc.NotSent(errWaits{})

type errWaits struct{}

func (errWaits) Error() string {
	return "the latest turn there was refused for safety, so automatic messages wait"
}

// Forever is the wait of a message a closed gate stops: no timer ends it.
const Forever = time.Duration(math.MaxInt64)

// The owner is told once that messages wait. That is recorded beside the setup notices, under a key of its own: any
// delivery into a conversation clears the conversation's setup notices.
const (
	noticePrefix = "refusal:"
	NoticeCode   = "safety_refusal"
)

// MarkTold records in told that the owner heard of conversation id's closed gate; newly is false when it was recorded.
func MarkTold(told map[string][]string, id string) (next map[string][]string, newly bool) {
	if len(told[noticePrefix+id]) > 0 {
		return told, false
	}
	next = maps.Clone(told)
	if next == nil {
		next = map[string][]string{}
	}
	next[noticePrefix+id] = []string{NoticeCode}
	return next, true
}

// Waiting is how many messages wait, as queued counts them, in each conversation told names.
func Waiting(told map[string][]string, queued func(id string) int) map[string]int {
	out := map[string]int{}
	for key := range told {
		if id, ok := strings.CutPrefix(key, noticePrefix); ok {
			out[id] = queued(id)
		}
	}
	return out
}

// Refused reports whether session c rests on a turn that ended in a safety refusal.
func Refused(c proto.Session) bool {
	return c.Status != proto.StatusWorking && !c.Starting && BlocksAutoRetry(c, c.TurnErrorCode)
}

// Gate keeps automatic messages out of an assistant conversation whose latest turn was refused. What was refused is still
// in the conversation, so each turn they start is refused as well. It is read off the conversation's row, and all it
// keeps is the owner's unused "Resume updates": a restart changes nothing, and what waits stays in its own queue as it
// is. The zero value is ready, and its lock is a leaf.
type Gate struct {
	mu      sync.Mutex
	resumed map[string]bool
}

// Resumed reports whether conversation id has a resume no turn has used.
func (g *Gate) Resumed(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.resumed[id]
}

// Resume lets one turn into conversation id although its latest was refused.
func (g *Gate) Resume(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.resumed == nil {
		g.resumed = map[string]bool{}
	}
	g.resumed[id] = true
}

// Take uses up conversation id's resume and reports whether there was one.
func (g *Gate) Take(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	had := g.resumed[id]
	delete(g.resumed, id)
	return had
}

type automaticKey struct{}

// Automatic marks what is sent with ctx as an automatic message. Anything else is a person's, and Admit lets it in.
func Automatic(ctx context.Context) context.Context {
	return context.WithValue(ctx, automaticKey{}, true)
}

// Admit is the one place that decides about an automatic message as it is sent into the conversation params name. While
// refused, the message goes in only on the conversation's resume, which it takes: of two at once, the other gets
// ErrWaits. The caller closes the pass when the send has returned.
func (g *Gate) Admit(ctx context.Context, params any, refused func(id string) bool) (*Pass, error) {
	p, _ := params.(map[string]any)
	id, _ := p["session_id"].(string)
	if ctx.Value(automaticKey{}) == nil || !refused(id) {
		return nil, nil
	}
	if !g.Take(id) {
		return nil, ErrWaits
	}
	return &Pass{gate: g, id: id}, nil
}

// Pass is a resume a message has taken. A nil Pass is a message that needed none.
type Pass struct {
	gate *Gate
	id   string
	used bool
}

// Used notes the node's answer: started is false only when it certainly started no turn.
func (p *Pass) Used(started bool) {
	if p != nil {
		p.used = started
	}
}

// Close gives the resume back unless the node was asked and may have started a turn.
func (p *Pass) Close() {
	if p != nil && !p.used {
		p.gate.Resume(p.id)
	}
}

// Over forgets the unused resume and the notice of each session of list that rests on a turn that ended normally. A row
// that only stands in for a conversation whose computer is away says nothing about its turn.
func (g *Gate) Over(list []proto.Session, told map[string][]string) (next map[string][]string, changed bool) {
	next = told
	for i := range list {
		c := &list[i]
		if c.Status != proto.StatusDone && c.Status != proto.StatusIdle || c.LogicalPlaceholder || c.Starting || c.TurnError != "" {
			continue
		}
		g.Take(c.SessionID)
		if len(next[noticePrefix+c.SessionID]) > 0 {
			if !changed {
				next, changed = maps.Clone(told), true
			}
			delete(next, noticePrefix+c.SessionID)
		}
	}
	return next, changed
}

// FromPerson reports whether an answer message carries what a person decided, which the gate lets through: the choice
// on a card or a to-do, a question the owner dropped, or an approval they gave or denied. A default, an expiry and a
// card that closed by itself are automatic. marker is an approval result's own marker, empty for other answers.
func FromPerson(marker, text string) bool {
	state := ""
	if marker != "" {
		_, state = prompts.ApprovalResultIdentity(marker + "\n" + text)
	} else if in := prompts.ParseInjected(text); in != nil {
		state = in.State
	}
	switch state {
	case "ask_answered", "ask_todo_answered", "ask_todo_dropped",
		"approval_approved", "approval_denied", "approval_applied", "approval_covered":
		return true
	}
	return false
}
