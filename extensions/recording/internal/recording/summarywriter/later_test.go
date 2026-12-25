package summarywriter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Minutes the store does not take are saved again, each time after a longer wait, and no model is asked for them twice.
func TestMinutesTheStoreDidNotTakeAreOnlySavedAgain(t *testing.T) {
	st, model, note := newFakeStore(), newFakeModel(), &fakeNotifier{}
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	now := fixedNow
	svc := newTestService(t, st, model, note, sw.WithClock(func() time.Time { return now }))
	seedMeeting(t, st, testRecID, nil)

	full := true
	var tries []time.Duration
	st.refuse = func(c kbdoc.Commit) error {
		if !full {
			return nil
		}
		if at := now.Sub(fixedNow); len(tries) == 0 || tries[len(tries)-1] != at { // one commit is sent several times
			tries = append(tries, at)
		}
		return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "no space left on device"}
	}
	for ; now.Sub(fixedNow) < 5*time.Hour; now = now.Add(2 * time.Minute) {
		_, _ = svc.WriteMinutes(t.Context(), 2)
	}
	if got := len(model.Calls()); got != 1 {
		t.Fatalf("%d model calls while the disk was full, want 1", got)
	}
	var waits []time.Duration
	for i := 1; i < len(tries); i++ {
		waits = append(waits, tries[i]-tries[i-1])
	}
	// 2, 4, 8, then 15 minutes, which the next round after them makes 16.
	if want := []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute}; !slices.Equal(waits[:4], want) || slices.Max(waits) != 16*time.Minute {
		t.Fatalf("waits %v, want %v and none longer", waits, want)
	}
	if len(note.minutesWritten)+len(note.minutesFailed) != 0 {
		t.Fatal("nothing was saved, nothing failed: nobody is told")
	}

	full = false
	for range 40 {
		now = now.Add(2 * time.Minute)
		if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
	}
	if meta := st.meta(kbdoc.DomainID(testRecID)); meta["minutes_state"] != "ready" || len(model.Calls()) != 1 || len(note.minutesWritten) != 1 {
		t.Fatalf("with room again: %v, %d calls, %d told", meta["minutes_state"], len(model.Calls()), len(note.minutesWritten))
	}

	full = true
	if _, err := svc.AskMinutes(t.Context(), testRecID); err == nil || len(model.Calls()) != 1 {
		t.Fatalf("asking on a full disk must say so and ask no model: %v, %d calls", err, len(model.Calls()))
	}
}

// The user asks again while minutes wait to be saved: those answer the older request, so the model is asked anew.
func TestAskingAgainLeavesKeptMinutesBehind(t *testing.T) {
	st, model := newFakeStore(), newFakeModel()
	for range 2 {
		model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	}
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)
	st.refuse = func(c kbdoc.Commit) error {
		if slices.ContainsFunc(c.Docs, func(p kbdoc.DocPart) bool { return p.Kind == kbdoc.DocMinutes }) {
			return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "no space left on device"}
		}
		return nil // the request itself fits
	}
	_, _ = svc.WriteMinutes(t.Context(), 2)
	if _, err := svc.AskMinutes(t.Context(), testRecID); err == nil {
		t.Fatal("minutes that could not be saved must say so")
	}
	if got := len(model.Calls()); got != 2 {
		t.Fatalf("%d model calls, want one for each request", got)
	}
}

// Minutes that wait to be saved are the text's: the same words under a new number (the phone renamed the meeting) take
// them, other words do not.
func TestKeptMinutesGoByTheText(t *testing.T) {
	for _, newText := range []bool{false, true} {
		st, model := newFakeStore(), newFakeModel()
		model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
		model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
		svc := newTestService(t, st, model, nil)
		seedMeeting(t, st, testRecID, nil)
		st.refuse = func(kbdoc.Commit) error {
			return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "no space left on device"}
		}
		_, _ = svc.WriteMinutes(t.Context(), 2)
		st.refuse = nil

		snap, err := st.ReadSnapshot(t.Context(), testRecID, kbdoc.DocMeta, kbdoc.DocSegments)
		if err != nil {
			t.Fatal(err)
		}
		var docs []kbdoc.DocPart
		for _, p := range snap.Parts {
			if p.Kind == kbdoc.DocMeta {
				p.Content = bytes.Replace(p.Content, []byte(`"revision": 1`), []byte(`"revision": 4`), 1)
			} else if newText {
				p.Content = bytes.Replace(p.Content, []byte("4 MB"), []byte("8 MB"), 1)
			}
			docs = append(docs, p)
		}
		if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testRecID, BaseRevision: snap.Revision, Docs: docs}); err != nil {
			t.Fatal(err)
		}
		want := 1
		if newText {
			want = 2
		}
		if n, err := svc.WriteMinutes(t.Context(), 2); n != 1 || err != nil || len(model.Calls()) != want {
			t.Fatalf("new text %t: wrote %d, %v, %d calls, want %d", newText, n, err, len(model.Calls()), want)
		}
		if meta := st.meta(testRecID); meta["minutes_rev"] != float64(4) || meta["minutes_state"] != "ready" {
			t.Fatalf("new text %t: minutes of %v, %v", newText, meta["minutes_rev"], meta["minutes_state"])
		}
	}
}

// A call that failed on the way to the model says nothing about the recording: whatever its words, it is never counted
// against it, it waits longer each time, and the other recordings go on.
func TestAFailureOnTheWayIsNotTheModelsAnswer(t *testing.T) {
	const other = "00000000-0000-4000-8000-000000000002"
	for _, message := range []string{
		"failed to connect: dial tcp: connect: connection refused", "timeout: reading the settings", "503 Service Unavailable",
		"reply truncated by the proxy", "prompt is too long", "something else",
	} {
		st, model, note := newFakeStore(), newFakeModel(), &fakeNotifier{}
		for range 5 {
			model.setError(sw.PurposeMeetingMinutes, errors.New(message))
		}
		now := fixedNow
		svc := newTestService(t, st, model, note, sw.WithClock(func() time.Time { return now }))
		seedMeeting(t, st, testRecID, nil)
		for range 30 { // an hour of rounds: tried at 0, 2, 6, 14 and 30 minutes, next at 62
			if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
				t.Fatalf("%q: %v", message, err)
			}
			now = now.Add(2 * time.Minute)
		}
		meta := st.meta(kbdoc.DomainID(testRecID))
		if meta["minutes_fails"] != nil || meta["minutes_timeouts"] != nil || meta["minutes_state"] == "failed" || len(note.minutesFailed) != 0 {
			t.Errorf("%q: fails %v timeouts %v state %v", message, meta["minutes_fails"], meta["minutes_timeouts"], meta["minutes_state"])
		}
		if got := len(model.Calls()); got != 5 {
			t.Errorf("%q: %d calls in an hour, want 5", message, got)
		}
		// The first one waits; another meeting has its minutes at once.
		model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
		seedMeeting(t, st, other, nil)
		if n, err := svc.WriteMinutes(t.Context(), 2); n != 1 || err != nil || st.meta(kbdoc.DomainID(other))["minutes_state"] != "ready" {
			t.Errorf("%q: another meeting meanwhile: wrote %d, %v", message, n, err)
		}
		model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
		now = now.Add(20 * time.Minute)
		if n, err := svc.WriteMinutes(t.Context(), 2); n != 1 || err != nil {
			t.Errorf("%q: once it is over: wrote %d, %v", message, n, err)
		}
	}

	// Both due in one round: the first one's failure does not cost the second its turn.
	st, model := newFakeStore(), newFakeModel()
	model.setError(sw.PurposeMeetingMinutes, errors.New("provider error"))
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)
	seedMeeting(t, st, other, nil)
	if n, err := svc.WriteMinutes(t.Context(), 2); n != 1 || err != nil || len(model.Calls()) != 2 {
		t.Errorf("two meetings in a round: wrote %d, %v, %d calls", n, err, len(model.Calls()))
	}
}

// Each text has three tries of its own, and a try that ends after new text came is none of that text's (found by
// TestRecordingMinutesSettleProperty with either rule taken out).
func TestNewTextHasItsOwnTries(t *testing.T) {
	st := newFakeStore()
	seedMeeting(t, st, testRecID, nil)
	newText := func() {
		t.Helper()
		meta := st.meta(testRecID)
		meta["revision"] = meta["revision"].(float64) + 1
		raw, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testRecID, BaseRevision: st.revision(testRecID), Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}}}); err != nil {
			t.Fatal(err)
		}
	}
	during := func() {}
	svc := newTestService(t, st, minutesHookModel{fn: func(context.Context, string, string, string, int) ([]byte, error) {
		during()
		return nil, nil // no JSON: the text's own failure
	}}, nil)
	for step, want := range []string{"pending", "pending", "pending", "pending", "pending", "failed"} {
		during = func() {}
		if step == 2 { // it comes while the third try for the first text runs
			during = newText
		}
		if _, err := svc.WriteMinutes(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		if state := st.meta(testRecID)["minutes_state"]; state != want {
			t.Fatalf("try %d: %v, want %s", step+1, state, want)
		}
	}
}
