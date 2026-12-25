package nodekit

import (
	"encoding/json"
	"errors"
	"testing"
)

// A runtime puts the answer in front of a program's arguments as it is, so it is a list in every answer: an empty one for a
// session that is not a visitor's, and for a visitor's where nothing goes in front.
func TestARuntimeIsAlwaysAnsweredAList(t *testing.T) {
	front := `[]`
	if keepsVisitors {
		front = `["/bin/personad","visitor-run","v","--"]`
	}
	for _, c := range []struct{ bin, params, want string }{
		{"/bin/personad", `{"session_id":"v"}`, front},
		{"", `{"session_id":"v"}`, `[]`}, // as on a system without such a parent
		{"/bin/personad", `{"session_id":"owners"}`, `[]`},
		{"/bin/personad", `{}`, `[]`},
	} {
		res, err := VisitorRun(json.RawMessage(c.params), c.bin, nil, func(session string) bool { return session == "v" })
		if got, _ := json.Marshal(res); err != nil || string(got) != `{"command":`+c.want+`}` {
			t.Errorf("%s with %q is answered %s, %v; want the command %s", c.params, c.bin, got, err, c.want)
		}
	}
	if res, err := VisitorRun(json.RawMessage(`{"session_id":"v"}`), "/bin/personad", errors.New("no records"), nil); res != nil || err == nil {
		t.Errorf("without the records it is answered %v, %v", res, err)
	}
}

func TestTyped(t *testing.T) {
	quote := func(s string) string { return "<" + s + ">" }
	front := ""
	if keepsVisitors {
		front = "</bin/personad> <visitor-run> <v> <--> "
	}
	for command, want := range map[string]string{"pi": front + "pi", "pi --approve": front + "pi --approve", "pi-mine --approve": "pi-mine --approve"} {
		if got := VisitorTyped("/bin/personad", "v", command, "pi", quote); got != want {
			t.Errorf("%q is typed as %q, want %q", command, got, want)
		}
	}
	if got := VisitorTyped("", "v", "pi", "pi", quote); got != "pi" {
		t.Errorf("without personad: %q", got)
	}
}
