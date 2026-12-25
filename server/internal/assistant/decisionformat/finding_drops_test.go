package decisionformat

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNoteFindingDropsMarksACopy(t *testing.T) {
	in := []assistantwire.TodoDecisionOption{{Label: "Keep", LeadsTo: "Stays"}, {Label: "Drop", LeadsTo: "Goes", DropsFindings: []string{"F1", "F2"}}}
	out, question := NoteFindingDrops(i18n.En, in, "Which?")
	notice := FindingDropNotice(i18n.En, 1, in[1])
	if out[0].LeadsTo != "Stays" || out[1].LeadsTo != notice+"\nGoes" || out[1].FindingDropNotice != notice || question != "Which?\n\n"+notice {
		t.Fatalf("options = %+v, question = %q", out, question)
	}
	if in[1].LeadsTo != "Goes" || in[1].FindingDropNotice != "" {
		t.Fatalf("the ask's own options were written: %+v", in[1])
	}
}
