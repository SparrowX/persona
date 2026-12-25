package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestWithOutOfBounds(t *testing.T) {
	brief := []string{"a", "b"}
	for _, c := range []struct {
		name      string
		own       []string
		brief     []string
		inHandoff bool
		want      []string
	}{
		{"no bounds", nil, nil, false, nil},
		{"new task", brief, brief, false, brief},
		{"rerun or spawned part", nil, brief, false, brief},
		{"own bounds on an existing brief", []string{"c", "b"}, brief, false, []string{"c", "b", "a"}},
		{"context handoff", nil, brief, true, nil},
		{"context handoff with own bounds", []string{"c"}, brief, true, []string{"c"}},
	} {
		want := "message"
		if c.want != nil {
			want += "\n\n" + prompts.RenderTaskOutOfBounds(c.want)
		}
		if got := WithOutOfBounds("message", c.own, c.brief, c.inHandoff); got != want {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
	}
}
