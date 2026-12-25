package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/recapalgo"
	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

func seedEnglishDay(t *testing.T, st *fakeStore, id string, textRev int, segments []map[string]any) {
	t.Helper()
	start := time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)
	meta := map[string]any{
		"id": id, "name": "All-day recording 2026-11-11", "revision": float64(1),
		"started_at": start.Format(time.RFC3339Nano), "duration": 3600.0,
		"language": "en-US", "device": "phone", "complete": true,
		"segments": len(segments), "chars": 200, "kind": "day", "day": "2026-11-11",
		"tz": "UTC", "part": 1, "next": len(segments) + 1, "base": 1, "text_rev": textRev,
		"updated": fixedNow.Format(time.RFC3339Nano),
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	rawSegs, _ := json.MarshalIndent(segments, "", "  ")
	if _, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: 0,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')},
			{Kind: kbdoc.DocSegments, Content: append(rawSegs, '\n')},
		},
	}); err != nil {
		t.Fatalf("seed day: %v", err)
	}
}

func TestWriteDayRecapsAdvancesRecapNotedTextAndSkipsUnchangedRound(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()

	const chunkNote = `{
  "summary": "Reviewed export limit",
  "entries": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit and assigned regression tests.",
  "timeline": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`

	model.setResponse(sw.PurposeCompress, chunkNote)
	model.setResponse(sw.PurposeCompress, mergeAnswer)
	svc := newTestService(t, st, model, nil)

	const id = "00000000-0000-4000-8000-000000000021"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		{"start": 60, "end": 120, "text": "Bo will add regression tests before Friday", "n": 2},
	}
	seedEnglishDay(t, st, id, 1, segs)

	n, err := svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("first WriteDayRecaps: %v", err)
	}
	if n != 1 {
		t.Fatalf("first WriteDayRecaps wrote %d, want 1", n)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_text"].(float64); got != 1 {
		t.Fatalf("recap_text = %v, want 1", meta["recap_text"])
	}
	if got, _ := meta["recap_noted_text"].(float64); got != 1 {
		t.Fatalf("recap_noted_text = %v, want 1", meta["recap_noted_text"])
	}
	callsAfterFirst := len(model.Calls())

	// A second round with no new transcript text must be a no-op and must not
	// invoke the model again or bump recap_version.
	n, err = svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("second WriteDayRecaps: %v", err)
	}
	if n != 0 {
		t.Fatalf("second WriteDayRecaps wrote %d on unchanged text_rev, want 0", n)
	}
	if got := len(model.Calls()); got != callsAfterFirst {
		t.Fatalf("model calls after unchanged round = %d, want %d", got, callsAfterFirst)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_version"].(float64); got != 1 {
		t.Fatalf("recap_version after unchanged round = %v, want 1", meta["recap_version"])
	}

	// Text that comes after the final recap is read for its notes (here no hour changed: nothing to ask) and makes no
	// recap due by itself: one asked for reads it all.
	meta["text_rev"] = float64(2)
	rawMeta, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := st.ReadSnapshot(ctx, kbdoc.DomainID(id))
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
	}); err != nil {
		t.Fatalf("bump text_rev: %v", err)
	}

	n, err = svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("third WriteDayRecaps: %v", err)
	}
	if got := len(model.Calls()); n != 0 || got != callsAfterFirst {
		t.Fatalf("third WriteDayRecaps wrote %d with %d calls after text_rev bump, want none", n, got-callsAfterFirst)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_noted_text"].(float64); got != 2 {
		t.Fatalf("recap_noted_text after text_rev bump = %v, want 2", meta["recap_noted_text"])
	}
	if err := svc.ArmDayRecap(ctx, id); err != nil {
		t.Fatal(err)
	}
	model.setResponse(sw.PurposeCompress, mergeAnswer)
	if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 1 || len(model.Calls()) != callsAfterFirst+1 {
		t.Fatalf("asked for: wrote %d (%v) with %d calls, want one recap of the notes there are", n, err, len(model.Calls())-callsAfterFirst)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_version"].(float64); got != 2 {
		t.Fatalf("recap_version after text_rev bump = %v, want 2", meta["recap_version"])
	}
}

type recapHookModel struct {
	base   *fakeModel
	onCall func(callNum int, purpose string)
	calls  int
}

func (m *recapHookModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	m.calls++
	if m.onCall != nil {
		m.onCall(m.calls, purpose)
	}
	return m.base.CompleteJSON(ctx, purpose, system, user, maxTokens)
}

func TestWriteDayRecapsPreservesConfirmedRecapTodos(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	baseModel := newFakeModel()

	const chunkNote = `{
  "summary": "Reviewed export limit and release notes",
  "entries": [{"from_line":1,"to_line":3,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [
    {"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2},
    {"who":"Ada","what":"Send release notes","by":"Friday","due_date":"2026-11-13","line":3}
  ]
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit and assigned follow-ups.",
  "timeline": [{"from_line":1,"to_line":3,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [
    {"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2},
    {"who":"Ada","what":"Send release notes","by":"Friday","due_date":"2026-11-13","line":3}
  ]
}`

	const id = "00000000-0000-4000-8000-000000000022"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		{"start": 60, "end": 120, "text": "Bo will add regression tests before Friday", "n": 2},
		{"start": 120, "end": 180, "text": "Ada will send release notes before Friday", "n": 3},
	}
	seedEnglishDay(t, st, id, 1, segs)

	updateMeta := func(mutate func(meta map[string]any)) {
		t.Helper()
		meta := st.meta(kbdoc.DomainID(id))
		mutate(meta)
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatalf("marshal meta: %v", err)
		}
		snap, err := st.ReadSnapshot(ctx, kbdoc.DomainID(id))
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: snap.Revision,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatalf("commit meta: %v", err)
		}
	}

	boTodo := map[string]any{
		"task": recapalgo.TaskKey("Bo", "Add regression test"),
		"at":   60.0,
		"todo": "todo-bo",
	}
	adaTodo := map[string]any{
		"task": recapalgo.TaskKey("Ada", "Send release notes"),
		"at":   120.0,
		"todo": "todo-ada",
	}
	updateMeta(func(meta map[string]any) {
		meta["recap_todos"] = []any{boTodo}
	})

	readActionTodos := func() map[string]string {
		t.Helper()
		raw := st.partBytes(kbdoc.DomainID(id), kbdoc.DocRecap)
		if len(raw) == 0 {
			t.Fatal("recap.json not written")
		}
		var doc struct {
			Actions []struct {
				Who    string `json:"who"`
				What   string `json:"what"`
				TodoID string `json:"todo_id"`
			} `json:"actions"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("decode recap.json: %v", err)
		}
		out := map[string]string{}
		for _, a := range doc.Actions {
			out[a.Who+":"+a.What] = a.TodoID
		}
		return out
	}

	hm := &recapHookModel{base: baseModel}
	svc := newTestService(t, st, hm, nil)

	// First generation (oldDoc == nil): must preserve recap_todos already in meta.json.
	baseModel.setResponse(sw.PurposeCompress, chunkNote)
	baseModel.setResponse(sw.PurposeCompress, mergeAnswer)
	if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 1 {
		t.Fatalf("first WriteDayRecaps = (%d, %v), want (1, nil)", n, err)
	}
	got := readActionTodos()
	if got["Bo:Add regression test"] != "todo-bo" {
		t.Errorf("first recap Bo todo_id = %q, want %q (all=%v)", got["Bo:Add regression test"], "todo-bo", got)
	}

	// Second generation (oldDoc != nil): asked for, with Ada's to-do confirmed
	// concurrently while the merge call is in flight; both TodoIDs must appear.
	if err := svc.ArmDayRecap(ctx, id); err != nil {
		t.Fatal(err)
	}
	hm.onCall = func(callNum int, _ string) {
		if callNum == 3 {
			updateMeta(func(meta map[string]any) {
				meta["recap_todos"] = []any{boTodo, adaTodo}
			})
		}
	}
	baseModel.setResponse(sw.PurposeCompress, mergeAnswer)
	if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 1 {
		t.Fatalf("second WriteDayRecaps = (%d, %v), want (1, nil)", n, err)
	}
	got = readActionTodos()
	if got["Bo:Add regression test"] != "todo-bo" || got["Ada:Send release notes"] != "todo-ada" {
		t.Fatalf("regenerated recap todos = %v, want Bo=todo-bo and Ada=todo-ada", got)
	}
}

func TestWriteDayRecapsModelOutageLeavesRecordPending(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()

	const chunkNote = `{
  "summary": "Reviewed export limit",
  "entries": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit and assigned regression tests.",
  "timeline": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`

	model.setError(sw.PurposeCompress, sw.ErrModelPaused)
	model.setError(sw.PurposeCompress, sw.ErrModelUnavailable)
	model.setError(sw.PurposeCompress, sw.ErrModelPaused)
	model.setError(sw.PurposeCompress, sw.ErrModelUnavailable)
	model.setResponse(sw.PurposeCompress, chunkNote)
	model.setResponse(sw.PurposeCompress, mergeAnswer)
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)

	const id = "00000000-0000-4000-8000-000000000023"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		{"start": 60, "end": 120, "text": "Bo will add regression tests before Friday", "n": 2},
	}
	seedEnglishDay(t, st, id, 1, segs)

	for i := 0; i < 4; i++ {
		n, err := svc.WriteDayRecaps(ctx, 5)
		if err != nil {
			t.Fatalf("outage round %d: unexpected error %v", i+1, err)
		}
		if n != 0 {
			t.Fatalf("outage round %d: wrote %d, want 0", i+1, n)
		}
	}
	meta := st.meta(kbdoc.DomainID(id))
	if meta["recap_state"] == "failed" {
		t.Fatalf("recap_state = failed after outages, want pending/empty")
	}
	if due := storedDayMeta(t, st, id).RecapDue; due == nil || due.Reason != "complete" || due.Fails != 0 || due.Timeouts != 0 {
		t.Fatalf("recap_due = %+v after outages, want the final one, no try counted", due)
	}
	if len(note.minutesFailed) != 0 {
		t.Fatalf("failed notifications = %d after outages, want 0", len(note.minutesFailed))
	}

	// Once the outage clears, the next round generates the recap normally.
	n, err := svc.WriteDayRecaps(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("recovery round: n=%d err=%v, want n=1 err=nil", n, err)
	}
	if got := st.meta(kbdoc.DomainID(id))["recap_state"]; got != "ready" {
		t.Fatalf("recap_state after recovery = %v, want ready", got)
	}
}

// The model's failures count for the hour it was asked about, and once no hour could be read, for the recap: three
// answers nothing could be read from each. Then the recap has failed, no notice says so, and new text on the same base
// starts nothing over; a request does.
func TestWriteDayRecapsStopsAfterFailureCap(t *testing.T) {
	st, model, note := newFakeStore(), &partsModel{fail: func(int) error { return sw.ErrModelTruncated }}, &fakeNotifier{}
	now := fixedNow
	svc := newTestService(t, st, model, note, sw.WithClock(func() time.Time { return now }))
	seedHours(t, st, 2)
	round := func(times int) {
		for range times {
			now = now.Add(2 * time.Minute)
			_, _ = svc.WriteDayRecaps(t.Context(), 5)
		}
	}
	round(12)
	due := storedDayMeta(t, st, testDayID).RecapDue
	if state := st.meta(testDayID)["recap_state"]; model.calls != 6 || state != "failed" || due == nil || due.Fails != 3 || len(note.minutesFailed) != 0 {
		t.Fatalf("%d calls, %v, %+v, %d notices; want three for each of two hours, failed, silent", model.calls, state, due, len(note.minutesFailed))
	}
	model.fail = nil
	bumpText(t, st, testDayID)
	round(3)
	if model.calls != 6 {
		t.Fatalf("%d more calls for the same hours after new text", model.calls-6)
	}
	if err := svc.ArmDayRecap(t.Context(), testDayID); err != nil {
		t.Fatal(err)
	}
	round(1)
	if state := st.meta(testDayID)["recap_state"]; model.calls != 9 || state != "ready" {
		t.Fatalf("asked for: %v after %d calls, want ready after 9", state, model.calls)
	}
}

// A call that runs out of time counts for the hour and for the recap that waits for it, which then wait 2, 4, 8 minutes.
func TestDayRecapWaitsAfterTimeouts(t *testing.T) {
	st, now := newFakeStore(), fixedNow
	var tried []time.Duration
	model := &partsModel{fail: func(int) error { tried = append(tried, now.Sub(fixedNow)); return sw.ErrModelTimeout }}
	svc := newTestService(t, st, model, &fakeNotifier{}, sw.WithClock(func() time.Time { return now }))
	seedHours(t, st, 1)
	for range 60 {
		_, _ = svc.WriteDayRecaps(t.Context(), 5)
		bumpText(t, st, testDayID)
		now = now.Add(time.Minute)
	}
	if want := []time.Duration{0, 2 * time.Minute, 6 * time.Minute, 14 * time.Minute}; !slices.Equal(tried, want) {
		t.Errorf("tried after %v, want %v", tried, want)
	}
	if m := storedDayMeta(t, st, testDayID); m.RecapState != "failed" || m.RecapDue == nil || m.RecapDue.Timeouts != 4 {
		t.Errorf("in the end %q %+v", m.RecapState, m.RecapDue)
	}
}

// bumpText is new text on the same base that left every hour as it was.
func bumpText(t *testing.T, st *fakeStore, id string) {
	t.Helper()
	meta := st.meta(kbdoc.DomainID(id))
	meta["revision"], meta["text_rev"] = meta["revision"].(float64)+1, meta["text_rev"].(float64)+1
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: kbdoc.DomainID(id), BaseRevision: st.revision(kbdoc.DomainID(id)),
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: mustJSON(t, meta)}}}); err != nil {
		t.Fatal(err)
	}
}

func TestAskDayRecapSilentSkipsPushAndRejectsTrimmedWithoutCommit(t *testing.T) {
	const chunkNote = `{
  "summary": "Reviewed export limit",
  "entries": [{"from_line":1,"to_line":1,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": []
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit.",
  "timeline": [{"from_line":1,"to_line":1,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": []
}`

	t.Run("silent AskDayRecap does not arm or deliver push notifications", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setResponse(sw.PurposeCompress, chunkNote)
		model.setResponse(sw.PurposeCompress, mergeAnswer)
		note := &fakeNotifier{took: []string{"push", "room"}}
		svc := newTestService(t, st, model, note, sw.WithPushChannels("push", "room"))

		const id = "00000000-0000-4000-8000-000000000027"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		res, err := svc.AskDayRecap(ctx, id, true)
		if err != nil {
			t.Fatalf("AskDayRecap(silent=true): %v", err)
		}
		if res == nil || res.Version != 1 {
			t.Fatalf("unexpected recap result: %+v", res)
		}
		if len(note.recapWritten) != 0 {
			t.Fatalf("silent AskDayRecap delivered %d push notifications, want 0", len(note.recapWritten))
		}
		meta := st.meta(kbdoc.DomainID(id))
		if pushed, _ := meta["recap_push"].(bool); pushed {
			t.Fatalf("silent AskDayRecap armed recap_push=true: %+v", meta)
		}
	})

	t.Run("AskDayRecap rejects trimmed day recording without mutating meta", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		svc := newTestService(t, st, model, &fakeNotifier{})

		const id = "00000000-0000-4000-8000-000000000028"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		meta := st.meta(kbdoc.DomainID(id))
		meta["trimmed_at"] = fixedNow.Add(24 * time.Hour).Format(time.RFC3339Nano)
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: st.revision(kbdoc.DomainID(id)),
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatal(err)
		}
		revBefore := st.revision(kbdoc.DomainID(id))

		_, err = svc.AskDayRecap(ctx, id, true)
		if !errors.Is(err, sw.ErrTranscriptExpired) {
			t.Fatalf("AskDayRecap on trimmed day err = %v, want ErrTranscriptExpired", err)
		}
		if gotRev := st.revision(kbdoc.DomainID(id)); gotRev != revBefore {
			t.Fatalf("AskDayRecap on trimmed day mutated meta revision %d -> %d", revBefore, gotRev)
		}
		after := st.meta(kbdoc.DomainID(id))
		if asks, _ := after["recap_asks"].(float64); asks != 0 {
			t.Fatalf("recap_asks on trimmed day = %v, want 0", after["recap_asks"])
		}
	})

	t.Run("silent refresh arms waiting evening push when recap_wait is true", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setResponse(sw.PurposeCompress, chunkNote)
		model.setResponse(sw.PurposeCompress, mergeAnswer)
		note := &fakeNotifier{took: []string{"push", "room"}}
		svc := newTestService(t, st, model, note, sw.WithPushChannels("push", "room"))

		const id = "00000000-0000-4000-8000-000000000029"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		meta := st.meta(kbdoc.DomainID(id))
		meta["recap_wait"] = true
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: st.revision(kbdoc.DomainID(id)),
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatal(err)
		}

		res, err := svc.AskDayRecap(ctx, id, true)
		if err != nil {
			t.Fatalf("AskDayRecap(silent=true) with recap_wait=true: %v", err)
		}
		if res == nil || res.Version != 1 {
			t.Fatalf("unexpected recap result: %+v", res)
		}
		if len(note.recapWritten) != 1 {
			t.Fatalf("recapWritten notifications = %d, want 1 (waiting evening push must not be swallowed)", len(note.recapWritten))
		}
		after := st.meta(kbdoc.DomainID(id))
		if wait, _ := after["recap_wait"].(bool); wait {
			t.Fatalf("recap_wait stayed true after silent refresh armed waiting push: %+v", after)
		}
	})

	t.Run("AskDayRecap aborts without mutating meta if concurrently trimmed during CAS", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()

		const id = "00000000-0000-4000-8000-00000000002a"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		var trimRev int64
		wrapped := &commitHookStore{
			fakeStore: st,
			beforeCommit: func(c kbdoc.Commit) {
				if trimRev != 0 || c.DomainID != kbdoc.DomainID(id) {
					return
				}
				meta := st.meta(kbdoc.DomainID(id))
				meta["trimmed_at"] = fixedNow.Add(24 * time.Hour).Format(time.RFC3339Nano)
				rawMeta, err := json.MarshalIndent(meta, "", "  ")
				if err != nil {
					t.Errorf("marshal trimmed meta: %v", err)
					return
				}
				rec, err := st.Commit(ctx, kbdoc.Commit{
					DomainID:     kbdoc.DomainID(id),
					BaseRevision: st.revision(kbdoc.DomainID(id)),
					Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
				})
				if err != nil {
					t.Errorf("inject concurrent trim: %v", err)
					return
				}
				trimRev = rec.Revision
			},
		}
		svc := sw.New(wrapped, model, sw.WithClock(func() time.Time { return fixedNow }))

		_, err := svc.AskDayRecap(ctx, id, true)
		if !errors.Is(err, sw.ErrTranscriptExpired) {
			t.Fatalf("AskDayRecap err = %v, want ErrTranscriptExpired", err)
		}
		if trimRev == 0 {
			t.Fatal("concurrent trim hook did not fire")
		}
		if gotRev := st.revision(kbdoc.DomainID(id)); gotRev != trimRev {
			t.Fatalf("meta revision after concurrent trim = %d, want %d (must not commit ask onto trimmed day)", gotRev, trimRev)
		}
		after := st.meta(kbdoc.DomainID(id))
		if asks, _ := after["recap_asks"].(float64); asks != 0 {
			t.Fatalf("recap_asks after concurrent trim = %v, want 0", after["recap_asks"])
		}
	})
}

type commitHookStore struct {
	*fakeStore
	beforeCommit func(kbdoc.Commit)
}

func (s *commitHookStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if s.beforeCommit != nil {
		s.beforeCommit(c)
	}
	return s.fakeStore.Commit(ctx, c)
}

// One all-day recording that cannot be saved does not hold up the others.
func TestOneDayThatCannotBeSavedDoesNotHoldUpTheOthers(t *testing.T) {
	st, model, note := newFakeStore(), &partsModel{}, &fakeNotifier{took: []string{"app"}}
	now := fixedNow
	svc := newTestService(t, st, model, note, sw.WithClock(func() time.Time { return now }), sw.WithPushChannels("app"))
	const other = "00000000-0000-4000-8000-000000000062"
	seedHours(t, st, 2)
	seedEnglishDay(t, st, other, 1, []map[string]any{{"start": 0, "end": 30, "text": "Bo spoke about the plan", "n": 1}})
	st.refuse = func(c kbdoc.Commit) error {
		if c.DomainID == testDayID {
			return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "input/output error"}
		}
		return nil
	}
	for range 3 {
		_, _ = svc.WriteDayRecaps(t.Context(), 1)
		now = now.Add(2 * time.Minute)
	}
	if state := st.meta(other)["recap_state"]; state != "ready" || len(note.recapWritten) != 1 {
		t.Errorf("the other day is %v, told %d times", state, len(note.recapWritten))
	}
}

// What becomes due after an outage is tried at once, not when the waits of the outage are over.
func TestARecapThatComesDueDoesNotSitOutAnOutage(t *testing.T) {
	st, now := newFakeStore(), time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	model := &partsModel{fail: func(int) error { return sw.ErrModelFailed }}
	svc := newTestService(t, st, model, &fakeNotifier{}, sw.WithClock(func() time.Time { return now }))
	seedHours(t, st, 3)
	meta := st.meta(testDayID)
	meta["complete"], meta["duration"] = false, 4*3600
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testDayID, BaseRevision: st.revision(testDayID), Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: mustJSON(t, meta)}}}); err != nil {
		t.Fatal(err)
	}
	evening := time.Date(2026, 11, 11, 21, 0, 0, 0, time.UTC)
	for ; now.Before(evening); now = now.Add(2 * time.Minute) {
		_, _ = svc.WriteDayRecaps(t.Context(), 1)
	}
	if model.calls > 12 {
		t.Errorf("%d tries in nine hours of an outage", model.calls)
	}
	model.fail = nil
	_, _ = svc.WriteDayRecaps(t.Context(), 1)
	if state := st.meta(testDayID)["recap_state"]; state != "ready" {
		t.Errorf("at the evening's time: %v", state)
	}
}

// A finished day whose final recap an earlier version wrote is not written again because that version kept no mark of it.
func TestAFinishedDayOfAnEarlierVersionStaysFinished(t *testing.T) {
	st, model, note := newFakeStore(), &partsModel{}, &fakeNotifier{took: []string{"app"}}
	svc := newTestService(t, st, model, note, sw.WithPushChannels("app"))
	seedHours(t, st, 3)
	meta := st.meta(testDayID)
	for k, v := range map[string]any{"recap_state": "ready", "recap_version": 3, "recap_final": true, "recap_text": 1, "recap_noted_text": 1, "recap_pushed": true} {
		meta[k] = v
	}
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testDayID, BaseRevision: st.revision(testDayID), Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: mustJSON(t, meta)}}}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := svc.WriteDayRecaps(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
	}
	if m := storedDayMeta(t, st, testDayID); model.calls != 0 || len(note.recapWritten) != 0 || m.RecapVersion != 3 || !m.RecapComplete || m.RecapState != "ready" {
		t.Errorf("%d calls, %d notices, version %d, mark %t, %q", model.calls, len(note.recapWritten), m.RecapVersion, m.RecapComplete, m.RecapState)
	}
	// More of the day arrives: its hour is read, and a request writes the recap from all of it.
	bumpText(t, st, testDayID)
	if _, err := svc.AskDayRecap(t.Context(), testDayID, false); err != nil || model.calls != 4 {
		t.Errorf("asked: %v after %d calls, want 4", err, model.calls)
	}
}

// The owner erases everything that was said: no notes of it stay.
func TestAnErasedDayKeepsNoNotes(t *testing.T) {
	st, model := newFakeStore(), &partsModel{}
	svc := newTestService(t, st, model, nil)
	seedHours(t, st, 3)
	if _, err := svc.WriteDayRecaps(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	notes := func() string { return string(st.aux[testDayID+"/recap_notes.json"]) }
	if !strings.Contains(notes(), "The cap stays") {
		t.Fatalf("no notes to begin with: %s", notes())
	}
	m := storedDayMeta(t, st, testDayID)
	m.Base++
	if _, _, err := svc.RepairDay(t.Context(), testDayID, &m, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(notes(), "The cap stays") {
		t.Errorf("still there: %s", notes())
	}
}
