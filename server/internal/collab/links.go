package collab

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A resolution's links to todos and decision cards are the owner's (#18605, decision 4). The chair may propose some at
// the end of its summary; a proposal links nothing until the owner confirms it. Links are references: they change
// neither the run nor the todo or card, and nobody is told.

// LinkResolution replaces what runID's resolution links to. The caller has checked that each new target exists.
func (e *Engine) LinkResolution(ctx context.Context, req collabwire.LinkResolutionRequest) (collabwire.GroupRun, error) {
	defer e.lock()()
	var todos []wireids.TodoID
	for _, id := range req.TodoIDs {
		if strings.TrimSpace(string(id)) == "" {
			return collabwire.GroupRun{}, fmt.Errorf("%w: empty todo id", ErrInvalidInput)
		}
		if !slices.Contains(todos, id) {
			todos = append(todos, id)
		}
	}
	if len(todos) > collabwire.MaxLinkedTodos || utf8.RuneCountInString(string(req.DecisionCardRef)) > collabwire.MaxCardRefRunes {
		return collabwire.GroupRun{}, fmt.Errorf("%w: too many links", ErrInvalidInput)
	}
	actor, ok, err := e.store.GetMember(ctx, req.GroupID, req.ActorID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok || actor.Role != collabwire.GroupMemberRoleOwner {
		return collabwire.GroupRun{}, ErrUnauthorizedSpeaker
	}
	run, ok, err := e.store.GetRun(ctx, req.RunID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok || run.GroupID != req.GroupID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s", ErrNotFound, req.RunID)
	}
	if run.Resolution == nil {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s has no resolution to link", ErrInvalidTransition, req.RunID)
	}
	resolution := *run.Resolution
	resolution.LinkedTodoIds, resolution.DecisionCardRef = todos, req.DecisionCardRef
	run.Resolution, run.UpdatedAt = &resolution, e.now()
	if err := e.commitTurnChange(func() error { return e.store.PutRun(ctx, run) }); err != nil {
		return collabwire.GroupRun{}, err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindPhaseChanged, GroupID: run.GroupID, RunID: run.ID,
		Epoch: run.Epoch, Detail: "resolution links changed", At: run.UpdatedAt})
	return run, nil
}

// proposalLine is one proposal as a chair may write it: its label in Latin letters, with a list mark, emphasis or a
// full-width colon tolerated, and one id.
var proposalLine = lazyre.New("^[-*\\s]*(?i:link (todo|card))\\**\\s*[:\\x{FF1A}]\\**\\s*[`<]?([A-Za-z0-9][A-Za-z0-9_-]*)[`>]?\\.?$")

// linkProposals takes the chair's proposals off the end of its summary: lines of the form "Link todo: <id>" and
// "Link card: <id>", as its prompt asks for. Lines elsewhere in the text, and more proposals than a resolution holds,
// are the chair's words and stay.
func linkProposals(text string) (summary string, todos []wireids.TodoID, card wireids.InteractionID) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	end := len(lines)
	for ; end > 0; end-- {
		line := strings.TrimSpace(lines[end-1])
		if line == "" {
			continue
		}
		m := proposalLine.FindStringSubmatch(line)
		if m == nil || utf8.RuneCountInString(m[2]) > collabwire.MaxCardRefRunes {
			break
		}
		if strings.EqualFold(m[1], "card") {
			id := wireids.InteractionID(m[2])
			if card != "" && card != id {
				break
			}
			card = id
			continue
		}
		if id := wireids.TodoID(m[2]); !slices.Contains(todos, id) {
			if len(todos) == collabwire.MaxProposedTodos {
				break
			}
			todos = append(todos, id)
		}
	}
	if summary = strings.TrimSpace(strings.Join(lines[:end], "\n")); summary == "" {
		return strings.TrimSpace(text), nil, "" // nothing but proposals is no summary: keep the answer as it came
	}
	slices.Reverse(todos)
	return summary, todos, card
}
