package summarywriter_test

import (
	"testing"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// The host remembers a recording's save keys on disk: a new process must not use one again.
func TestSaveKeysAreNewInEveryProcess(t *testing.T) {
	st, model := newFakeStore(), newFakeModel()
	seedMeeting(t, st, testRecID, nil)
	seen := map[string]bool{}
	st.refuse = func(c kbdoc.Commit) error {
		if c.IdempotencyKey == "" || seen[c.IdempotencyKey] {
			t.Errorf("save key %q: empty or used before", c.IdempotencyKey)
		}
		if len(c.IdempotencyKey) > kbdoc.MaxIdempotencyKeyLen {
			t.Errorf("save key of %d bytes", len(c.IdempotencyKey))
		}
		seen[c.IdempotencyKey] = true
		return nil
	}
	for range 3 { // three processes, one after the other
		svc := newTestService(t, st, model, nil)
		for range 2 {
			model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
			if _, err := svc.AskMinutes(t.Context(), testRecID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(seen) != 12 { // each request saves that it was made, then the minutes
		t.Fatalf("%d saves, want 12", len(seen))
	}
}
