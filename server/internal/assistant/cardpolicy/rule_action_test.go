package cardpolicy

import "testing"

func TestRuleActionReadsOnlyGoAheadsARuleMayCover(t *testing.T) {
	for _, c := range []struct {
		question, choice, action string
		yes, ok                  bool
	}{
		{"Merge the PR now?", "Yes", "merge", true, true},
		{"Merge the PR now?", "Yes (recommended)", "merge", true, true},
		{"Merge the PR now?", "No", "merge", false, true},
		{"Merge the PR now?", "Later, after the release", "", false, false},
		{"Push this branch?", "Continue", "push", true, true},
		{"Deploy-test now?", "Approve", "deploy-test", true, true},
		{"The PR is green. What next?", "Merge", "merge", true, true},
		{"The PR is green. What next?", "Merge the PR now", "merge", true, true},
		{"The PR is green. What next?", "Deploy to test", "deploy-test", true, true},
		{"The PR is green. What next?", "Wait for the review", "", false, false},
		// What a rule never covers, however the answer reads.
		{"Deploy-production now?", "Yes", "", false, false},
		{"Send the message now?", "Yes", "", false, false},
		{"Delete the files?", "Yes", "", false, false},
		{"Spend the money?", "Yes", "", false, false},
		{"Force-push over the release branch?", "Push", "", false, false},
		{"Ready for production?", "Deploy to test", "", false, false},
		{"Which model?", "Yes", "", false, false},
	} {
		action, yes, ok := RuleAction(c.question, c.choice)
		if action != c.action || yes != c.yes || ok != c.ok {
			t.Errorf("RuleAction(%q, %q) = %q %v %v, want %q %v %v", c.question, c.choice, action, yes, ok, c.action, c.yes, c.ok)
		}
	}
}
