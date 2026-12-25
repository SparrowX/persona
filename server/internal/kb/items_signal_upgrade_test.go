package kb

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestTaggingSignalUpgradeOnlyStrongAdditionsInvalidateTags(t *testing.T) {
	for _, tc := range []struct {
		name string
		next []string
		old  []string
		want bool
	}{
		{name: "authored added", old: []string{kbwire.SignalViewed}, next: []string{kbwire.SignalAuthored, kbwire.SignalViewed}, want: true},
		{name: "mentions added", old: []string{kbwire.SignalViewed}, next: []string{kbwire.SignalMentions, kbwire.SignalViewed}, want: true},
		{name: "comment mentions added", old: nil, next: []string{kbwire.SignalCommentMentions}, want: true},
		{name: "viewed added", old: nil, next: []string{kbwire.SignalViewed}, want: false},
		{name: "strong signal removed", old: []string{kbwire.SignalAuthored}, next: nil, want: false},
		{name: "same signals reordered", old: []string{kbwire.SignalAuthored, kbwire.SignalMentions}, next: []string{kbwire.SignalMentions, kbwire.SignalAuthored}, want: false},
		{name: "unknown signal added", old: nil, next: []string{"unknown"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taggingSignalUpgrade(tc.next, tc.old); got != tc.want {
				t.Fatalf("taggingSignalUpgrade() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTaggingChangedIncludesSignalUpgrade(t *testing.T) {
	tagged := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	old := &Item{Title: "Synthetic document", Tagging: Tagging{TaggedAt: tagged}, Signals: []string{kbwire.SignalViewed}}
	next := *old
	next.Signals = []string{kbwire.SignalAuthored, kbwire.SignalViewed}
	if !next.taggingChanged(old) {
		t.Fatal("an authorship upgrade must invalidate the previous tag result")
	}

	next.Signals = []string{kbwire.SignalViewed}
	if next.taggingChanged(old) {
		t.Fatal("unchanged title, body, time and signals must not invalidate tags")
	}
}

func TestItemAboutIncludesSignalEvidence(t *testing.T) {
	old := &Item{Title: "Synthetic document", Signals: []string{kbwire.SignalViewed}}
	upgraded := *old
	upgraded.Signals = slices.Concat(old.Signals, []string{kbwire.SignalCommentMentions})
	if itemAbout(old) == itemAbout(&upgraded) {
		t.Fatal("retry fingerprints must change when the model's signal evidence changes")
	}
}
