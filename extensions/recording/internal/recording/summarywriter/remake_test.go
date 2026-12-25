package summarywriter_test

import (
	"context"
	"testing"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

// A request that comes while the model writes (the owner's, a photo's) is not settled by the minutes of the one before:
// the next round makes them again, once.
func TestARequestWhileTheModelWritesIsKept(t *testing.T) {
	for name, ask := range map[string]func(*sw.Service) error{
		"the owner's": func(s *sw.Service) error { return s.ArmRegeneration(context.Background(), testRecID, false) },
		"a photo's":   func(s *sw.Service) error { return s.MaterialChanged(context.Background(), testRecID) },
	} {
		st, calls, note := newFakeStore(), 0, &fakeNotifier{}
		seedMeeting(t, st, testRecID, nil)
		var svc *sw.Service
		svc = newTestService(t, st, minutesHookModel{fn: func(context.Context, string, string, string, int) ([]byte, error) {
			calls++
			if calls == 1 {
				if err := ask(svc); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			return []byte(validMinutesAnswer), nil
		}}, note)
		for round, want := range []struct {
			calls int
			state string
		}{{1, "pending"}, {2, "ready"}, {2, "ready"}} {
			if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
				t.Fatal(err)
			}
			if state := st.meta(testRecID)["minutes_state"]; calls != want.calls || state != want.state {
				t.Errorf("%s, round %d: %d calls and %v, want %d and %s", name, round+1, calls, state, want.calls, want.state)
			}
		}
		if len(note.minutesWritten) != 1 {
			t.Errorf("%s: told %d times, want once, with the second", name, len(note.minutesWritten))
		}
	}
}

// Finished minutes are made again after a photo came or went, once and without a notice. A recording that has none to
// change is left alone.
func TestMaterialChangedMakesFinishedMinutesAgain(t *testing.T) {
	st, model, note := newFakeStore(), newFakeModel(), &fakeNotifier{}
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	svc := newTestService(t, st, model, note)
	seedMeeting(t, st, testRecID, nil)
	for step, want := range []int{1, 1, 2, 2} {
		if step == 2 {
			if err := svc.MaterialChanged(t.Context(), testRecID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
		if got := len(model.Calls()); got != want {
			t.Fatalf("round %d: %d calls, want %d", step+1, got, want)
		}
	}
	if len(note.minutesWritten) != 1 {
		t.Errorf("%d notices, want the first minutes' only", len(note.minutesWritten))
	}

	for name, change := range map[string]func(map[string]any){
		"still going on":   func(m map[string]any) { m["complete"] = false },
		"all day":          func(m map[string]any) { m["kind"], m["minutes_version"] = "day", 1 },
		"failed at once":   func(m map[string]any) { m["minutes_state"] = "failed" },
		"its text expired": func(m map[string]any) { m["trimmed_at"], m["minutes_version"] = fixedNow, 1 },
	} {
		st := newFakeStore()
		seedMeeting(t, st, testRecID, change)
		before := st.revision(testRecID)
		if err := newTestService(t, st, model, note).MaterialChanged(t.Context(), testRecID); err != nil || st.revision(testRecID) != before {
			t.Errorf("%s: %v, saved %t", name, err, st.revision(testRecID) != before)
		}
	}
	if err := svc.MaterialChanged(t.Context(), "00000000-0000-4000-8000-0000000000ff"); err != nil {
		t.Errorf("an unknown recording: %v", err)
	}
}

// A photo after new text does not silence the minutes of that text (found by TestRecordingMinutesSettleProperty with the
// rule taken out). An upload leaves the state as it is, so finished minutes behind their recording are waited for.
func TestAPhotoAfterNewTextKeepsTheNotice(t *testing.T) {
	for name, tc := range map[string]struct{ revision, told int }{"new text": {2, 1}, "nothing new": {1, 0}} {
		st, model, note := newFakeStore(), newFakeModel(), &fakeNotifier{}
		model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
		svc := newTestService(t, st, model, note)
		seedMeeting(t, st, testRecID, func(m map[string]any) {
			m["revision"], m["minutes_state"], m["minutes_rev"], m["minutes_version"] = tc.revision, "ready", 1, 1
		})
		if err := svc.MaterialChanged(t.Context(), testRecID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
		if len(model.Calls()) != 1 || len(note.minutesWritten) != tc.told {
			t.Errorf("%s: %d calls, told %d times, want 1 and %d", name, len(model.Calls()), len(note.minutesWritten), tc.told)
		}
	}
}

// Minutes that fail again after another request are told again, though the recording's revision is the same.
func TestFailingAgainAfterARequestIsAnotherEvent(t *testing.T) {
	st, model, note := newFakeStore(), newFakeModel(), &fakeNotifier{}
	for range 6 {
		model.setError(sw.PurposeMeetingMinutes, sw.ErrModelNoObject)
	}
	svc := newTestService(t, st, model, note)
	seedMeeting(t, st, testRecID, nil)
	for range 2 {
		for range 3 {
			if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
				t.Fatal(err)
			}
		}
		if err := svc.ArmRegeneration(t.Context(), testRecID, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(note.minutesFailed) != 2 || note.minutesFailed[0] == note.minutesFailed[1] {
		t.Fatalf("events %+v, want two that differ", note.minutesFailed)
	}
}
