package prwait

// PREvent* are the evidence.pr_event values accepted on a PR/MR wait.
const (
	PREventMerged           = "merged"
	PREventTerminal         = "terminal"
	PREventTerminalOrReview = "terminal_or_review"
)

const parkMergeReview = "merge_review"

// PREventIssue validates a park evidence pr_event against its kind and the linked PR/MR platform. It returns a
// correction message prefixed with "evidence.pr_event", or "" when the combination is accepted. The URL booleans
// describe the evidence URL as classified by the root package: isGitHubPR is an exact github.com pull URL,
// isBareMR is a bare GitLab-style /merge_requests/<n> link, and isOtherReview is any other review link.
//
// The two failure classes stay distinct: a kind/event combination that cannot express the wait (for example
// merge_review with a terminal event, or terminal_or_review on a GitHub PR) names the kind to use instead; a URL
// whose platform cannot observe the event keeps the legacy platform message.
func PREventIssue(kind, event string, isGitHubPR, isBareMR, isOtherReview bool) string {
	if event == "" {
		return ""
	}
	switch event {
	case PREventMerged, PREventTerminal, PREventTerminalOrReview:
	default:
		return `evidence.pr_event: unknown value "` + event + `"; use "merged", "terminal" or "terminal_or_review"`
	}
	switch kind {
	case parkExternalEvent:
		// Every event describes an external PR/MR outcome.
	case parkMergeReview:
		switch event {
		case PREventTerminal:
			return `evidence.pr_event for kind "merge_review": "terminal" waits for the PR/MR to close and belongs to kind "external_event" with waiting_on="external_event"; a review wait supports "merged", or omit pr_event`
		case PREventTerminalOrReview:
			if isGitHubPR {
				return `evidence.pr_event for kind "merge_review": GitHub terminal-or-review events use kind "external_event" with waiting_on="external_event"; a GitHub merge_review wait supports only "merged", or omit pr_event`
			}
			if !isBareMR {
				// The link platform cannot observe review events; fall through to the platform message.
			}
		}
	default:
		return `evidence.pr_event applies only to kind "external_event" or "merge_review"; remove it for kind "` + kind + `"`
	}
	if !isGitHubPR && !isBareMR && (!isOtherReview || event == PREventTerminalOrReview) {
		return `evidence.pr_event (PR/MR URL: merged or terminal states; terminal_or_review requires GitHub, otherwise use watch)`
	}
	return ""
}
