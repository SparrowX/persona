package permconfirm_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Only a recommendation that grants execution waits for the owner's press; an option beside it does not change that.
func TestGrantsByPress(t *testing.T) {
	options := []assistantwire.TodoDecisionOption{{Label: "Let it run", GrantsExecute: true}, {Label: "Keep reading"}, {GrantsExecute: true}}
	for recommend, want := range map[string]bool{"Let it run": true, "Keep reading": false, "": false, "Something else": false} {
		if got := permconfirm.GrantsByPress(options, recommend); got != want {
			t.Errorf("GrantsByPress(%q) = %v, want %v", recommend, got, want)
		}
	}
}
