package tuisubmit

import (
	"encoding/json"
	"errors"
	"testing"
)

// A message Stop cancelled fails no turn, idle or during one: only its receipt says so. A turn the model service failed
// and a message that did not go in for another reason still fail theirs.
func TestTUIStoppedInputFailsNoTurn(t *testing.T) {
	const prompt, failed, over = `{"type":"user","message":{"content":"first"}}`,
		`{"type":"assistant","isApiErrorMessage":true,"message":{"id":"m","content":[{"type":"text","text":"API Error: 500"}]}}`, `{"type":"system","subtype":"turn_duration"}`
	untyped := errors.New("the input box did not take a message")
	const note = "Interactive Claude Code did not get your message (the input box did not take a message). Send it again."
	for _, c := range []struct {
		name   string
		err    error
		rows   []string
		failed bool
		text   string
	}{
		{"stopped while idle", ErrInputStopped, nil, false, "Request interrupted by user"},
		{"stopped during a turn", ErrInputStopped, []string{prompt, over}, false, ""},
		{"stopped during a turn the model fails", ErrInputStopped, []string{prompt, failed, over}, true, "API Error: 500"},
		{"not typed while idle", untyped, nil, true, note},
		{"not typed during a turn", untyped, []string{prompt, over}, true, note},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr := NewTranslator()
			var events []map[string]any
			for i, row := range c.rows {
				events = append(events, tr.Row([]byte(row))...)
				if i == 0 {
					events = append(events, tr.Undelivered(c.err, 1)...)
				}
			}
			if len(c.rows) == 0 {
				events = tr.Undelivered(c.err, 1)
			}
			var results []map[string]any
			for _, ev := range events {
				if ev["type"] == "result" {
					results = append(results, ev)
				}
			}
			if len(results) != 1 || results[0]["is_error"] != c.failed || results[0]["result"] != c.text || tr.Busy() {
				raw, _ := json.Marshal(events)
				t.Fatalf("one result, failed %v, saying %q; got %s", c.failed, c.text, raw)
			}
		})
	}
}
