package prwait

import (
	"strings"
	"testing"
)

func TestPREventIssue(t *testing.T) {
	const platformMsg = "evidence.pr_event (PR/MR URL: merged or terminal states; terminal_or_review requires GitHub, otherwise use watch)"
	cases := []struct {
		name                        string
		kind, event                 string
		github, bareMR, otherReview bool
		wantEmpty                   bool
		wantContains                []string
		wantNotContains             []string
	}{
		{name: "external merged github", kind: parkExternalEvent, event: PREventMerged, github: true, wantEmpty: true},
		{name: "external terminal github", kind: parkExternalEvent, event: PREventTerminal, github: true, wantEmpty: true},
		{name: "external terminal_or_review github", kind: parkExternalEvent, event: PREventTerminalOrReview, github: true, wantEmpty: true},
		{name: "external merged bare MR", kind: parkExternalEvent, event: PREventMerged, bareMR: true, wantEmpty: true},
		{name: "external terminal bare MR", kind: parkExternalEvent, event: PREventTerminal, bareMR: true, wantEmpty: true},
		{name: "external review bare MR", kind: parkExternalEvent, event: PREventTerminalOrReview, bareMR: true, wantEmpty: true},
		{name: "external merged other review", kind: parkExternalEvent, event: PREventMerged, otherReview: true, wantEmpty: true},
		{name: "external terminal other review", kind: parkExternalEvent, event: PREventTerminal, otherReview: true, wantEmpty: true},
		{name: "review merged github", kind: parkMergeReview, event: PREventMerged, github: true, wantEmpty: true},
		{name: "review merged bare MR", kind: parkMergeReview, event: PREventMerged, bareMR: true, wantEmpty: true},
		{name: "review merged other review", kind: parkMergeReview, event: PREventMerged, otherReview: true, wantEmpty: true},
		{name: "review terminal_or_review bare MR", kind: parkMergeReview, event: PREventTerminalOrReview, bareMR: true, wantEmpty: true},

		{name: "unknown event", kind: parkExternalEvent, event: "approved", github: true,
			wantContains: []string{`unknown value "approved"`, PREventMerged, PREventTerminal}},
		{name: "review terminal github", kind: parkMergeReview, event: PREventTerminal, github: true,
			wantContains: []string{`kind "merge_review"`, `belongs to kind "external_event"`, `waiting_on="external_event"`}},
		{name: "review terminal bare MR", kind: parkMergeReview, event: PREventTerminal, bareMR: true,
			wantContains: []string{`kind "merge_review"`, `belongs to kind "external_event"`}},
		{name: "review terminal_or_review github uses external_event", kind: parkMergeReview, event: PREventTerminalOrReview, github: true,
			wantContains:    []string{`kind "merge_review"`, `kind "external_event"`, `waiting_on="external_event"`},
			wantNotContains: []string{"requires GitHub"}},
		{name: "review review-event other host", kind: parkMergeReview, event: PREventTerminalOrReview, otherReview: true,
			wantContains: []string{platformMsg}},
		{name: "external terminal non-PR url", kind: parkExternalEvent, event: PREventTerminal,
			wantContains: []string{platformMsg}},
		{name: "external review-event non-review url", kind: parkExternalEvent, event: PREventTerminalOrReview,
			wantContains: []string{platformMsg}},
		{name: "person_reply event", kind: "person_reply", event: PREventMerged, github: true,
			wantContains: []string{`applies only to kind "external_event" or "merge_review"`}},
		{name: "watch event", kind: "watch", event: PREventTerminal, bareMR: true,
			wantContains: []string{`applies only to kind "external_event" or "merge_review"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PREventIssue(tc.kind, tc.event, tc.github, tc.bareMR, tc.otherReview)
			if tc.wantEmpty {
				if got != "" {
					t.Fatalf("PREventIssue() = %q, want empty", got)
				}
				return
			}
			if !strings.HasPrefix(got, "evidence.pr_event") {
				t.Fatalf("message %q does not keep the evidence.pr_event prefix", got)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(got, want) {
					t.Fatalf("message %q does not contain %q", got, want)
				}
			}
			for _, banned := range tc.wantNotContains {
				if strings.Contains(got, banned) {
					t.Fatalf("message %q must not contain %q", got, banned)
				}
			}
		})
	}
}

func TestPREventIssueEmptyEvent(t *testing.T) {
	if got := PREventIssue(parkMergeReview, "", true, false, false); got != "" {
		t.Fatalf("empty event must be allowed: %q", got)
	}
}
