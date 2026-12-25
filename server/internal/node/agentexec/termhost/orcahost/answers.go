package orcahost

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Requests only Orca takes the answer to (#41220, docs/integrations/orca.md). Since 1.4.321 Orca takes the answer to a
// chat's request, and a change of its permission mode, from nobody but a person in one of its own apps, and counts the
// local socket, which the bridge is on, as an agent. The bridge then puts a request on the phone as a card to read that
// says where to answer it, and offers no permission mode but the one the chat runs in (orcaControls).

const (
	// orcaReadLong: a card to read that was up for this long ended because its time ran out, not at once.
	orcaReadLong = time.Hour
	// orcaReadTries is how many times in a row a card to read may end at once before it is left alone: the hub knows its
	// id from an earlier life of the bridge (the next one is new), or nobody is to be told (a folder kept off the apps).
	orcaReadTries = 3
)

// orcaAnswers is what the bridge knows of who may answer the running Orca's requests.
type orcaAnswers struct {
	runtime string    // the Orca it is known of (its runtime id); "" for none
	inOrca  bool      // that one takes answers only in its own apps
	asked   time.Time // non-zero when Orca was last asked and did not say: not again on that runtime before orcaStatusMaxAge
}

// takesAnswers reports whether the Orca running now takes the answer to a chat's request from here. Orca is asked once
// (orcart.TakesAnswers), and again when it was started again, after an update too. While it does not say, it counts as
// yes: an answer it then turns down says it (answersInOrca).
func (b *Bridge) takesAnswers(ctx context.Context) bool {
	id := b.c.RuntimeID()
	b.mu.Lock()
	known := b.answers
	b.mu.Unlock()
	if id != "" && known.runtime == id && known.asked.IsZero() {
		return !known.inOrca
	}
	if known.runtime == id && !known.asked.IsZero() && b.now().Sub(known.asked) < orcaStatusMaxAge {
		return true
	}
	takes, err := b.c.TakesAnswers(ctx)
	switch {
	case err != nil:
		b.mu.Lock()
		b.answers = orcaAnswers{runtime: cmp.Or(b.c.RuntimeID(), id), asked: b.now()}
		b.mu.Unlock()
		return true
	case !takes:
		b.answersInOrca()
		return false
	}
	b.mu.Lock()
	b.answers = orcaAnswers{runtime: b.c.RuntimeID()}
	b.mu.Unlock()
	return true
}

// answersInOrca notes that the Orca running now takes answers only in its own apps.
func (b *Bridge) answersInOrca() {
	id := b.c.RuntimeID()
	b.mu.Lock()
	already := id != "" && b.answers.runtime == id && b.answers.inOrca && b.answers.asked.IsZero()
	b.answers = orcaAnswers{runtime: id, inOrca: true}
	b.mu.Unlock()
	if !already {
		b.logf("orca bridge: this Orca takes the answer to a chat's request only in its own apps: requests are shown to read")
	}
}

// readAgain has a's card to read, which ended at now after being up for up, put up again under the next id while Orca
// still waits; one that keeps ending at once is left alone.
func (a *orcaAsk) readAgain(up time.Duration, now time.Time) {
	at := now
	if a.atOnce++; up >= orcaReadLong {
		a.atOnce = 0
	} else if a.atOnce >= orcaReadTries {
		return
	} else {
		at = at.Add(orcaAskRetry)
	}
	a.attempt, a.retryAt = a.attempt+1, at
}

// orcaToRead makes ix, the card of one of Orca's requests, a card to read: the apps show what it asks and where to
// answer it, and take no answer. They lock such a card as a whole, the paging through its questions too, so several
// questions are one text, each with its choices under it.
func orcaToRead(ix *proto.Interaction) {
	ix.TerminalOnly, ix.AnswerIn = true, proto.AnswerAppOrca
	if len(ix.Questions) < 2 {
		return
	}
	var parts []string
	for i, q := range ix.Questions {
		lines := []string{fmt.Sprintf("%d. %s", i+1, q.Question)}
		for _, o := range q.Options {
			choice := "• " + o.Label
			if o.Description != "" {
				choice += " — " + o.Description
			}
			lines = append(lines, choice)
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	ix.Questions = []proto.Question{{Question: strings.Join(parts, "\n\n"), Options: []proto.QuestionOption{}}}
}
