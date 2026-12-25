package docwriter_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// What an upload does to the minutes made before it: the same text keeps finished ones, new text has them made again,
// and either gives failed ones another chance.
func TestAnUploadAndTheMinutesBeforeIt(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		newText     bool
		wantState   string
		wantCurrent bool // the minutes are of the newest revision
		wantQuiet   int
	}{
		{"finished, the same text", "ready", false, "ready", true, 2},
		{"finished, new text", "ready", true, "ready", false, 0},
		{"failed, new text", "failed", true, "pending", false, 0},
		{"failed, the same text", "failed", false, "pending", false, 0},
	} {
		st, svc := newMemService(t)
		put := func(revision int64, extra bool) {
			t.Helper()
			u := meetingUpload()
			u.Revision = revision
			if extra {
				last := u.Segments[len(u.Segments)-1]
				last.Start, last.End, last.Text = last.End+1, last.End+5, "one more line"
				u.Segments = append(u.Segments, last)
			}
			if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 120, Complete: true}); err != nil {
				t.Fatalf("%s: upload %d: %v", tc.name, revision, err)
			}
		}
		put(1, false)
		snap, err := st.ReadSnapshot(t.Context(), testDomain, kbdoc.DocMeta)
		if err != nil {
			t.Fatal(err)
		}
		m := metaOf(t, st, testDomain)
		m.MinutesState, m.MinutesAsks, m.MinutesQuiet = docwriter.MinutesState(tc.state), 2, 2
		if tc.state == "failed" {
			m.MinutesFails, m.MinutesFailRev, m.MinutesFailReason = 3, m.Revision, "unusable"
		} else {
			m.MinutesRev, m.MinutesVersion = m.Revision, 1
		}
		raw, _ := json.Marshal(m)
		if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testDomain, BaseRevision: snap.Revision, Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}}}); err != nil {
			t.Fatal(err)
		}
		put(9, tc.newText)
		got := metaOf(t, st, testDomain)
		if string(got.MinutesState) != tc.wantState || (got.MinutesRev >= got.Revision) != tc.wantCurrent || got.MinutesFails != 0 || got.MinutesQuiet != tc.wantQuiet {
			t.Errorf("%s: %q, minutes of %d at %d, %d fails, quiet %d", tc.name, got.MinutesState, got.MinutesRev, got.Revision, got.MinutesFails, got.MinutesQuiet)
		}
	}
}

// Failed minutes are not waited for when the new upload has no words to make them from.
func TestAnUploadWithoutWordsAfterFailedMinutes(t *testing.T) {
	st, svc := newMemService(t)
	put := func(revision int64, words bool) {
		t.Helper()
		u := meetingUpload()
		u.Revision = revision
		if !words {
			u.Segments = nil
		}
		if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 120, Complete: true}); err != nil {
			t.Fatalf("upload %d: %v", revision, err)
		}
	}
	put(1, true)
	m := metaOf(t, st, testDomain)
	m.MinutesState, m.MinutesFails, m.MinutesFailRev = "failed", 3, m.Revision
	snap, err := st.ReadSnapshot(t.Context(), testDomain, kbdoc.DocMeta)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testDomain, BaseRevision: snap.Revision, Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}}}); err != nil {
		t.Fatal(err)
	}
	put(9, false)
	if got := metaOf(t, st, testDomain); got.MinutesState != "" || got.MinutesFails != 0 {
		t.Errorf("no words: %q after %d fails, want no state", got.MinutesState, got.MinutesFails)
	}
	put(10, true)
	if got := metaOf(t, st, testDomain); got.MinutesState == "failed" {
		t.Errorf("words again: %q", got.MinutesState)
	}
}
