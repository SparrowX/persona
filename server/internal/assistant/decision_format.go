package assistant

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
)

// The decision text helpers live in decisionformat (#25309); the root keeps its names for them.
const (
	decisionHeadlineMaxRunes        = decisionformat.HeadlineMaxRunes
	decisionEvidenceMaxRunes        = decisionformat.EvidenceMaxRunes
	decisionCardOptionsMaxRunes     = decisionformat.CardOptionsMaxRunes
	decisionCardRecommendMaxRunes   = decisionformat.CardRecommendMaxRunes
	decisionCardMetaMaxRunes        = decisionformat.CardMetaMaxRunes
	decisionCardVerdictPrefixMargin = decisionformat.CardVerdictPrefixMargin
	decisionOptionMinLeadsRunes     = decisionformat.OptionMinLeadsRunes
	decisionCardFirstScreenMaxRunes = decisionformat.CardFirstScreenMaxRunes
)

var (
	splitDecisionText     = decisionformat.Split
	clipWordSafe          = decisionformat.ClipWordSafe
	appendDecisionDetail  = decisionformat.AppendDetail
	clipMultilineWordSafe = decisionformat.ClipMultilineWordSafe
	clipMultilineRaw      = decisionformat.ClipMultilineRaw
	closeOpenMarkdown     = decisionformat.CloseOpenMarkdown
	cleanDecisionText     = decisionformat.Clean
	isTokenRune           = decisionformat.IsTokenRune
)

// decisionHeadlineAndDetail resolves a decision ask's concise first-screen headline (<= 120 runes) and
// collapsible detail text for both new (Headline + EvidenceDetail) and legacy (Reason-only) records.
func decisionHeadlineAndDetail(a *acceptAsk) (headline, detail string) {
	if a == nil {
		return "", ""
	}
	if strings.TrimSpace(a.Headline) != "" {
		head, overflow := splitDecisionText(a.Headline, decisionHeadlineMaxRunes)
		return head, appendDecisionDetail(overflow, a.EvidenceDetail)
	}
	head, overflow := splitDecisionText(a.Reason, decisionHeadlineMaxRunes)
	return head, appendDecisionDetail(overflow, a.EvidenceDetail)
}

func decisionFullQuestion(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	return decisionformat.FullQuestion(a.Reason, a.Headline, a.EvidenceDetail)
}

func fullOptionLeadsToSlice(options []DecisionOption, full []string, idx int) string {
	if idx >= 0 && idx < len(full) && full[idx] != "" {
		return full[idx]
	}
	if idx >= 0 && idx < len(options) {
		return options[idx].LeadsTo
	}
	return ""
}

func fullOptionLeadsTo(a *acceptAsk, idx int) string {
	if a == nil {
		return ""
	}
	return fullOptionLeadsToSlice(a.Options, a.OptionLeadsFull, idx)
}

func hasOptionLeadsOverflow(a *acceptAsk) bool {
	if a == nil {
		return false
	}
	for _, f := range a.OptionLeadsFull {
		if f != "" {
			return true
		}
	}
	return false
}

func fullDecisionOptions(a *acceptAsk) []DecisionOption {
	if a == nil || len(a.Options) == 0 {
		return nil
	}
	if !hasOptionLeadsOverflow(a) {
		return a.Options
	}
	out := make([]DecisionOption, len(a.Options))
	for i, o := range a.Options {
		o.LeadsTo = fullOptionLeadsTo(a, i)
		out[i] = o
	}
	return out
}

func fullCostOfWaiting(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	return cmp.Or(a.CostOfWaitingFull, a.CostOfWaiting)
}
