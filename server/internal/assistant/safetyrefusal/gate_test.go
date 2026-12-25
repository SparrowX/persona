package safetyrefusal

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const refusal = "The model's safeguards flagged this request."

func TestClosedOnlyOnARefusal(t *testing.T) {
	for name, c := range map[string]struct {
		row  proto.Session
		want bool
	}{
		"refused":          {proto.Session{Status: proto.StatusDone, TurnError: refusal}, true},
		"refused, offline": {proto.Session{Status: proto.StatusOffline, TurnError: refusal}, true},
		"no fallback left": {proto.Session{Status: proto.StatusDone, TurnError: "x", TurnErrorCode: proto.TurnErrorModelFallbackUnavailable}, true},
		"working":          {proto.Session{Status: proto.StatusWorking, TurnError: refusal}, false},
		"starting":         {proto.Session{Status: proto.StatusIdle, Starting: true, TurnError: refusal}, false},
		"answered":         {proto.Session{Status: proto.StatusDone, LastText: "I can't help with that."}, false},
		"rate limit":       {proto.Session{Status: proto.StatusDone, TurnError: "API Error: 429 too many requests"}, false},
		"overloaded":       {proto.Session{Status: proto.StatusDone, TurnError: "API Error: 529 overloaded_error"}, false},
		"network":          {proto.Session{Status: proto.StatusDone, TurnError: "API Error: Connection error."}, false},
	} {
		if got := Refused(c.row); got != c.want {
			t.Errorf("%s: refused=%v, want %v", name, got, c.want)
		}
	}
}

// Whatever happens in a conversation, each resume opens its gate for at most one turn, and a turn that ends normally
// leaves neither a resume nor a notice behind.
func TestOneTurnForEachResume(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var g Gate
		told := map[string][]string{"c": {"launcher_missing"}}
		open := false
		for _, step := range rapid.SliceOf(rapid.SampledFrom([]string{"resume", "take", "tell", "answered"})).Draw(t, "steps") {
			switch step {
			case "resume":
				g.Resume("c")
				open = true
			case "take":
				if g.Take("c") != open {
					t.Fatalf("a turn went in: open=%v", open)
				}
				open = false
			case "tell":
				before := len(Waiting(told, func(string) int { return 1 }))
				next, newly := MarkTold(told, "c")
				if told = next; newly != (before == 0) {
					t.Fatalf("told again=%v with %d notices", newly, before)
				}
			case "answered":
				told, _ = g.Over([]proto.Session{{SessionID: "c", Status: proto.StatusDone}}, told)
				if open = false; len(Waiting(told, func(string) int { return 1 })) != 0 {
					t.Fatal("the notice is still there")
				}
			}
			if g.Resumed("c") != open || len(told["c"]) != 1 {
				t.Fatalf("after %s: resumed=%v open=%v told=%v", step, g.Resumed("c"), open, told)
			}
		}
	})
}

// Only an automatic message into a refused conversation needs a resume, takes it, and gives it back unless the node may
// have started a turn.
func TestAdmitTakesAResumeOnce(t *testing.T) {
	params := map[string]any{"session_id": "c"}
	refused := func(string) bool { return true }
	auto := Automatic(t.Context())
	for name, c := range map[string]struct {
		send func(*Pass)
		left bool
	}{
		"stopped before the node":  {func(*Pass) {}, true},
		"the node started nothing": {func(p *Pass) { p.Used(false) }, true},
		"a turn may have started":  {func(p *Pass) { p.Used(true) }, false},
	} {
		var g Gate
		if _, err := g.Admit(auto, params, refused); !errors.Is(err, ErrWaits) {
			t.Fatalf("without a resume: %v", err)
		}
		g.Resume("c")
		for from, pass := range map[string]func() (*Pass, error){
			"a person's message":        func() (*Pass, error) { return g.Admit(t.Context(), params, refused) },
			"into an open conversation": func() (*Pass, error) { return g.Admit(auto, params, func(string) bool { return false }) },
		} {
			p, err := pass()
			p.Used(true)
			if p.Close(); p != nil || err != nil || !g.Resumed("c") {
				t.Fatalf("%s: %v %v, resume left %v", from, p, err, g.Resumed("c"))
			}
		}
		p, err := g.Admit(auto, params, refused)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.Admit(auto, params, refused); !errors.Is(err, ErrWaits) {
			t.Fatalf("a second one while the first is sent: %v", err)
		}
		c.send(p)
		if p.Close(); g.Resumed("c") != c.left {
			t.Fatalf("%s: resume left %v, want %v", name, g.Resumed("c"), c.left)
		}
	}
}

// A row that stands in for a conversation whose computer is away is no finished turn.
func TestOnlyAFinishedTurnIsOver(t *testing.T) {
	for name, c := range map[string]struct {
		row  proto.Session
		over bool
	}{
		"done":        {proto.Session{Status: proto.StatusDone}, true},
		"idle":        {proto.Session{Status: proto.StatusIdle}, true},
		"placeholder": {proto.Session{Status: proto.StatusIdle, LogicalPlaceholder: true}, false},
		"offline":     {proto.Session{Status: proto.StatusOffline}, false},
		"working":     {proto.Session{Status: proto.StatusWorking}, false},
		"starting":    {proto.Session{Status: proto.StatusIdle, Starting: true}, false},
		"failed":      {proto.Session{Status: proto.StatusDone, TurnError: refusal}, false},
	} {
		var g Gate
		g.Resume("c")
		told, _ := MarkTold(nil, "c")
		c.row.SessionID = "c"
		if _, over := g.Over([]proto.Session{c.row}, told); over != c.over || g.Resumed("c") == c.over {
			t.Errorf("%s: over=%v, resume left %v", name, over, g.Resumed("c"))
		}
	}
}
