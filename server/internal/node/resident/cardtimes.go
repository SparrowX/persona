package resident

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// cardTimeKeep is how long a waiting card's time is kept while nobody asks for
// the card again: longer than any card waits (nodeclient.HookTimeout, and
// runtimeextras.ReadCardWait — 24 h — for a card to read, #41220), so what is
// left is of a runtime that never came back.
const cardTimeKeep = 25 * time.Hour

// CardTimes keeps when each waiting card of the runtimes was first asked for.
// A runtime whose ask was cut off, because the hub link dropped or the node
// stopped, asks again under the same id. The hub takes that for the card it
// shows only when it was created at the same time (askround.SameOccurrence);
// otherwise it is another request under a used id, and the hub refuses it. The
// time is kept from before the hub hears of the card until the runtime has the
// outcome, over a restart of the node too, and a request that asks for
// something else under an old id gets a time of its own (#41354).
type CardTimes struct{ first *occurrenceStore }

// NewCardTimes keeps the times in the node's data directory, for the node that
// starts after this one; "" keeps them in memory only.
func NewCardTimes(dataDir string) *CardTimes {
	return newCardTimes(dataDir, time.Now)
}

func newCardTimes(dataDir string, now func() time.Time) *CardTimes {
	path := ""
	if dataDir != "" {
		path = filepath.Join(dataDir, "run", "runtime-cards.json")
	}
	return &CardTimes{first: newOccurrenceStore(path, cardTimeKeep, now)}
}

// Ask gives ix, a card a runtime asks for now, its creation time: when it was
// first asked for if it still waits, else now. A card without a lasting id (not
// Resumable) is a new one each time. ctx is the runtime's request; the one
// returned carries the card to where the hub is asked (hooks.Authorize). gone is
// closed when the runtime's connection ends. The caller defers the returned
// function so every end of the request drops its kept time, except a cut-off
// ask (hooks.ErrDisconnected) or an outcome whose reply did not reach the
// runtime.
func (c *CardTimes) Ask(ctx context.Context, runtime string, ix *proto.Interaction, now time.Time, gone <-chan struct{}) (context.Context, func()) {
	ix.CreatedAt = now
	if !ix.Resumable {
		return ctx, func() {}
	}
	key := cardKey(runtime, *ix)
	at, waits := c.first.recall(key)
	if !waits {
		at = now
	}
	ix.CreatedAt = at
	var (
		mu       sync.Mutex
		asked    bool
		cutOff   bool
		answered bool
		ended    bool
	)
	ctx = hooks.WithWaiting(ctx, func() { c.first.remember(key, at) }, func(ans bool, err error) {
		mu.Lock()
		asked = true
		cutOff = errors.Is(err, hooks.ErrDisconnected)
		answered = ans
		mu.Unlock()
	})
	return ctx, func() {
		mu.Lock()
		if ended {
			mu.Unlock()
			return
		}
		ended = true
		keepCutOff := cutOff
		keepOnReplyFail := !asked || answered
		mu.Unlock()
		if keepCutOff {
			return
		}
		forget := func(writeErr error) {
			if keepOnReplyFail {
				if writeErr != nil {
					return // the answer did not get to the runtime: it asks again, and the hub has it
				}
				select {
				case <-gone:
					return
				default:
				}
			}
			c.first.forget(key)
		}
		if !rpc.AfterReplyErr(ctx, forget) {
			forget(nil)
		}
	}
}

// cardKey names one request of a runtime: the card's id, and what it asks, so
// that another request under an old id is not taken for it. A tool call without
// its input is known by its summary. Input fields contribute their schema only
// (never values).
func cardKey(runtime string, ix proto.Interaction) string {
	input := strings.TrimSpace(string(ix.ToolInput))
	if input == "" || input == "null" {
		input = ix.Summary
	}
	questions, _ := json.Marshal(ix.Questions)
	form, _ := json.Marshal(ix.Elicitation)
	var fields []byte
	if len(ix.Fields) > 0 {
		schema := make([]struct {
			Key         string `json:"k"`
			Label       string `json:"l"`
			Placeholder string `json:"p,omitempty"`
			Secret      bool   `json:"s,omitempty"`
			Optional    bool   `json:"o,omitempty"`
		}, len(ix.Fields))
		for i, f := range ix.Fields {
			schema[i].Key, schema[i].Label, schema[i].Placeholder, schema[i].Secret, schema[i].Optional = f.Key, f.Label, f.Placeholder, f.Secret, f.Optional
		}
		fields, _ = json.Marshal(schema)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", []string{runtime, ix.SessionID, ix.ID, ix.Kind, ix.ToolName, input, ix.Plan, string(questions), string(form), string(fields), strconv.FormatBool(ix.TerminalOnly), string(ix.AnswerIn)}))
	return hex.EncodeToString(sum[:])
}
