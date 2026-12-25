package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// partsModel answers a recap's parts and its whole, each citing the first line it was given. ok counts the answers to
// each question; fail, when set, is asked before the nth call.
type partsModel struct {
	calls int
	ok    map[string]int
	fail  func(call int) error
}

var citedLine = regexp.MustCompile(`\[(\d+)\]`)

func (m *partsModel) CompleteJSON(_ context.Context, _, _, user string, _ int) ([]byte, error) {
	m.calls++
	if m.fail != nil {
		if err := m.fail(m.calls); err != nil {
			return nil, err
		}
	}
	if m.ok == nil {
		m.ok = map[string]int{}
	}
	m.ok[user]++
	line := "1"
	if at := citedLine.FindStringSubmatch(user); at != nil {
		line = at[1]
	}
	entry := fmt.Sprintf(`[{"from_line":%[1]s,"to_line":%[1]s,"kind":"meeting","title":"Review","points":[{"text":"The cap stays","line":%[1]s}]}]`, line)
	return []byte(`{"summary":"Reviewed the cap.","entries":` + entry + `,"timeline":` + entry + `,"actions":[]}`), nil
}

func (m *partsModel) askedTwice() (n int) {
	for _, times := range m.ok {
		n += times - 1
	}
	return n
}

const testDayID = "00000000-0000-4000-8000-000000000061"

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// seedHours is an all-day recording with one line in each of n hours: n parts.
func seedHours(t *testing.T, st *fakeStore, n int) {
	t.Helper()
	var lines []map[string]any
	for h := range n {
		lines = append(lines, map[string]any{"start": h * 3600, "end": h*3600 + 30, "text": fmt.Sprintf("Ada spoke about item %d of the plan", h), "n": h + 1})
	}
	seedEnglishDay(t, st, testDayID, 1, lines)
}

// A recap the store does not take is saved again, after longer waits, and none of its parts is asked for twice.
func TestARecapTheStoreDidNotTakeIsOnlySavedAgain(t *testing.T) {
	st, model, now := newFakeStore(), &partsModel{}, fixedNow
	svc := newTestService(t, st, model, &fakeNotifier{}, sw.WithClock(func() time.Time { return now }))
	seedHours(t, st, 5)
	model.fail = func(int) error { return sw.ErrModelPaused }
	_, _ = svc.WriteDayRecaps(t.Context(), 1) // the recap is due, then the disk fills up
	model.calls, model.fail = 0, nil
	full, refused := true, map[time.Time]bool{}
	st.refuse = func(kbdoc.Commit) error {
		if !full {
			return nil
		}
		refused[now] = true
		return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "no space left on device"}
	}
	for end := now.Add(4 * time.Hour); now.Before(end); now = now.Add(2 * time.Minute) {
		_, _ = svc.WriteDayRecaps(t.Context(), 1)
	}
	if model.calls != 1 {
		t.Fatalf("%d model calls while the disk was full, want 1: the first hour, whose notes wait to be stored", model.calls)
	}
	if len(refused) < 10 || len(refused) > 22 { // 0, 2, 6, 14, then every 16 minutes
		t.Errorf("tried to save it in %d rounds of 120", len(refused))
	}
	full = false
	for range 9 {
		_, _ = svc.WriteDayRecaps(t.Context(), 1)
		now = now.Add(2 * time.Minute)
	}
	if meta := st.meta(testDayID); meta["recap_state"] != "ready" || model.calls != 6 || model.askedTwice() != 0 {
		t.Fatalf("with room again: %v after %d calls", meta["recap_state"], model.calls)
	}

	// Asked for again, it is made anew of the notes, which are stored.
	if _, err := svc.AskDayRecap(t.Context(), testDayID, true); err != nil || model.calls != 7 {
		t.Fatalf("asked again: %v, %d calls, want 7", err, model.calls)
	}
}

// When one part fails the ones before it are kept: the next try asks for that one and the rest.
func TestOnlyTheMissingPartsAreAskedForAgain(t *testing.T) {
	for name, failure := range map[string]error{"on the way": sw.ErrModelFailed, "out of time": sw.ErrModelTimeout, "no answer": sw.ErrModelNoObject} {
		st, now := newFakeStore(), fixedNow
		model := &partsModel{fail: func(call int) error {
			if call == 4 || call == 5 { // the fourth hour, twice
				return failure
			}
			return nil
		}}
		svc := newTestService(t, st, model, &fakeNotifier{}, sw.WithClock(func() time.Time { return now }))
		seedHours(t, st, 5)
		for range 12 {
			_, _ = svc.WriteDayRecaps(t.Context(), 1)
			now = now.Add(2 * time.Minute)
		}
		if state := st.meta(testDayID)["recap_state"]; state != "ready" || model.calls != 8 || model.askedTwice() != 0 {
			t.Errorf("%s: %v after %d calls, %d answers paid twice; want ready after 8", name, state, model.calls, model.askedTwice())
		}
	}

	// A meeting too long for one call goes the same way.
	st, now, calls := newFakeStore(), fixedNow, 0
	seen := map[string]int{}
	svc := newTestService(t, st, minutesHookModel{fn: func(_ context.Context, _, _, user string, _ int) ([]byte, error) {
		if calls++; calls == 2 {
			return nil, sw.ErrModelFailed
		}
		seen[user]++
		return []byte(validMinutesAnswer), nil
	}}, nil, sw.WithClock(func() time.Time { return now }))
	seedMeeting(t, st, testRecID, nil)
	meta := st.meta(testRecID)
	var long []map[string]any
	for i := range 60 {
		long = append(long, map[string]any{"start": i * 10, "end": i*10 + 9, "text": strings.Repeat("word ", 100), "n": i + 1})
	}
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testRecID, BaseRevision: st.revision(testRecID), Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: mustJSON(t, meta)}, {Kind: kbdoc.DocSegments, Content: mustJSON(t, long)}}}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		_, _ = svc.WriteMinutes(t.Context(), 1)
		now = now.Add(2 * time.Minute)
	}
	for _, times := range seen {
		if times != 1 {
			t.Errorf("one part of a long meeting was paid for %d times", times)
		}
	}
	if len(seen) < 3 || st.meta(testRecID)["minutes_state"] != "ready" {
		t.Errorf("%d parts and the whole, %v; %d calls", len(seen), st.meta(testRecID)["minutes_state"], calls)
	}
}

// A failure without a reason may last for ever: the waits go on doubling, to four tries a day.
func TestAFailureWithoutAReasonIsTriedLessAndLess(t *testing.T) {
	st, now := newFakeStore(), fixedNow
	var tried []time.Time
	svc := newTestService(t, st, minutesHookModel{fn: func(context.Context, string, string, string, int) ([]byte, error) {
		tried = append(tried, now)
		return nil, errors.New("the provider said no")
	}}, nil, sw.WithClock(func() time.Time { return now }))
	seedMeeting(t, st, testRecID, nil)
	for end := now.Add(72 * time.Hour); now.Before(end); now = now.Add(2 * time.Minute) {
		_, _ = svc.WriteMinutes(t.Context(), 1)
	}
	if len(tried) < 12 || len(tried) > 22 {
		t.Errorf("%d tries in three days, want about 19", len(tried))
	}
	for i := 1; i < len(tried); i++ {
		wait, lasted := tried[i].Sub(tried[i-1]), tried[i-1].Sub(tried[0])
		if wait > 6*time.Hour+2*time.Minute || wait > lasted+4*time.Minute {
			t.Errorf("try %d came %v after the one before, with the trouble %v old", i+1, wait, lasted)
		}
	}
}
