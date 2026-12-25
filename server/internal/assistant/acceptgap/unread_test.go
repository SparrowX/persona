package acceptgap

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// A failed read is passed over only on what the node and its computer say: gone (not listed, the node has no such
// session, and the computer confirms it) or no transcript (listed, and it cannot be read or has none), both only on a
// connected computer whose session list is complete. A transcript too large to read always refuses. Every other
// failure may read later and refuses. confirmMissing is asked only when its answer decides.
func TestRapidClassifyUnread(t *testing.T) {
	codes := []string{"", "not_found", "session_gone", "transcript_too_large", "runtime_away", "refused", "unknown"}
	rapid.Check(t, func(rt *rapid.T) {
		fresh, listed, unreadable, confirmed := rapid.Bool().Draw(rt, "fresh"), rapid.Bool().Draw(rt, "listed"), rapid.Bool().Draw(rt, "unreadable"), rapid.Bool().Draw(rt, "confirmed missing")
		code := rapid.SampledFrom(codes).Draw(rt, "code")
		asked := false
		got := ClassifyUnread(fresh, listed, code, unreadable, func() bool { asked = true; return confirmed })
		notFound := code == "not_found" || code == "session_gone"
		want := UnreadMaybeLater
		switch {
		case code == "transcript_too_large":
			want = UnreadTooLarge
		case !fresh:
		case listed && (unreadable || notFound):
			want = UnreadNoTranscript
		case !listed && notFound && confirmed:
			want = UnreadGone
		}
		if got != want {
			rt.Fatalf("ClassifyUnread(fresh %t, listed %t, %q, unreadable %t, confirmed %t) = %v, want %v", fresh, listed, code, unreadable, confirmed, got, want)
		}
		if asked && (!fresh || listed || !notFound || code == "transcript_too_large") {
			rt.Fatalf("asked the computer when its answer could not decide: fresh %t, listed %t, %q", fresh, listed, code)
		}
	})
	// The recorded example: a gone session a bridge reports as session_gone.
	if got := ClassifyUnread(true, false, "session_gone", false, func() bool { return true }); got != UnreadGone {
		t.Fatalf("session_gone on a connected computer that confirms it = %v, want gone", got)
	}
}

// The refusal names each worker that may still be read, and says of one too large to read that trying again will not
// help; the note names only the workers passed over.
func TestUnreadErrorAndSkippedNote(t *testing.T) {
	g := NewAcceptedGapCheck(nil, NewUnreadReport("Helper", "box2", UnreadMaybeLater), NewUnreadReport("Big", "box3", UnreadTooLarge),
		NewUnreadReport("Gone", "box", UnreadGone))
	err := g.UnreadError("todo_1")
	if err == nil || !strings.Contains(err.Error(), `"Helper" on box2 could not be read in full`) || !strings.Contains(err.Error(), `"Big" on box3 is too large to read`) ||
		strings.Contains(err.Error(), `"Gone"`) || !strings.HasSuffix(err.Error(), "nothing was written") {
		t.Fatalf("refusal: %v", err)
	}
	if note := g.SkippedNote(); !strings.Contains(note, `"Gone" on box was not read because its session no longer exists`) || strings.Contains(note, "Helper") || strings.Contains(note, "Big") {
		t.Fatalf("note: %q", note)
	}
	if err := NewAcceptedGapCheck(nil, NewUnreadReport("Gone", "box", UnreadGone)).UnreadError("todo_1"); err != nil {
		t.Fatalf("a gone worker refused the acceptance: %v", err)
	}
}
