package decisionformat

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// FindingDropNotice says which findings option i drops.
func FindingDropNotice(l i18n.Lang, i int, o assistantwire.TodoDecisionOption) string {
	return i18n.T(l, "assistant-reports.finding_drop_option", i18n.Args{
		"n": i + 1, "label": o.Label, "ids": strings.Join(o.DropsFindings, ", "),
	})
}

// NoteFindingDrops tells each option that drops findings so, on a copy of options and at the end of question. Old rows
// read leads_to and text-only readers use question; the exact notice is kept apart so structured rows can omit only our
// copies.
func NoteFindingDrops(l i18n.Lang, options []assistantwire.TodoDecisionOption, question string) ([]assistantwire.TodoDecisionOption, string) {
	options = slices.Clone(options)
	for i, o := range options {
		if len(o.DropsFindings) > 0 {
			notice := FindingDropNotice(l, i, o)
			options[i].FindingDropNotice, options[i].LeadsTo = notice, notice+"\n"+o.LeadsTo
			question += "\n\n" + notice
		}
	}
	return options, question
}
