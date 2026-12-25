package kb

import (
	"encoding/json"
	"maps"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// The reconciliation transform only fills missing fields: for every randomized
// legacy record it never changes an explicit body state, keeps every existing
// signal and top-level field, and a second application is a no-op.
func TestLegacyItemReconcileRapidIdempotentAndPreserving(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{KindDoc, KindMeeting, KindEvent}).Draw(rt, "kind")
		contentPresent := rapid.Bool().Draw(rt, "content_present")
		content := ""
		if contentPresent {
			content = rapid.StringMatching(`[a-z ]{20,120}`).Draw(rt, "content")
		}
		bodyState := rapid.SampledFrom([]string{"", kbwire.BodyComplete, kbwire.BodyTruncated, kbwire.BodyPendingSync}).
			Draw(rt, "body_state")
		hasWriter := rapid.Bool().Draw(rt, "has_writer")
		writerBy := rapid.SampledFrom([]string{UserWriter, ExtensionWriter("synthetic"), ""}).Draw(rt, "writer_by")
		source := rapid.SampledFrom([]string{"", UserWriter, "lark", "synthetic-extension"}).Draw(rt, "source")
		existingSignals := rapid.SliceOf(rapid.SampledFrom([]string{
			kbwire.SignalMentions, kbwire.SignalCommentMentions, kbwire.SignalAuthored, kbwire.SignalViewed,
		})).Draw(rt, "signals")
		extraKey := rapid.Bool().Draw(rt, "extra_key")

		it := &Item{
			Kind:      kind,
			ID:        "rapid-id",
			Title:     "Rapid synthetic item",
			Content:   content,
			BodyState: bodyState,
			Signals:   existingSignals,
			Source:    source,
		}
		if bodyState == kbwire.BodyComplete {
			it.BodyBytes = len(content)
		} else if rapid.Bool().Draw(rt, "body_bytes") {
			it.BodyBytes = 7
		}
		if hasWriter {
			it.Writer = &kbwire.DocWriter{By: writerBy}
		}

		raw := map[string]any{"kind": kind, "id": "rapid-id", "content": content}
		if bodyState != "" {
			raw["body_state"] = bodyState
		}
		if len(existingSignals) > 0 {
			raw["signals"] = existingSignals
		}
		if it.Writer != nil {
			raw["writer"] = map[string]any{"by": writerBy}
		}
		if source != "" {
			raw["source"] = source
		}
		if extraKey {
			raw["locked_fields"] = []string{"tags"}
		}

		updates := legacyItemReconcileUpdates(it)
		originalKeys := maps.Clone(raw)
		for k, v := range updates {
			raw[k] = v
		}

		// Every key the pass does not change keeps its original value.
		for k, v := range originalKeys {
			if _, changed := updates[k]; changed {
				continue
			}
			if !legacyJSONEqual(v, raw[k]) {
				rt.Fatalf("key %q changed from %#v to %#v", k, v, raw[k])
			}
		}
		// An explicit body state is never overwritten.
		if bodyState != "" {
			if _, changed := updates["body_state"]; changed {
				rt.Fatalf("explicit body_state %q overwritten", bodyState)
			}
		} else if content != "" {
			if got, _ := raw["body_state"].(string); got != kbwire.BodyComplete {
				rt.Fatalf("body_state = %v, want complete for stored content", raw["body_state"])
			}
		}
		// Existing signals are preserved in order and authored is added at most once.
		finalSignals, _ := raw["signals"].([]string)
		for _, s := range existingSignals {
			if !legacyContainsString(finalSignals, s) {
				rt.Fatalf("existing signal %q removed: %v", s, finalSignals)
			}
		}
		origHasAuthored := legacyContainsString(existingSignals, kbwire.SignalAuthored)
		origAuthoredCount := legacyCountString(existingSignals, kbwire.SignalAuthored)
		ownershipProven := legacyItemOwnershipProven(it)
		wantPresent := origHasAuthored || ownershipProven
		if got := legacyContainsString(finalSignals, kbwire.SignalAuthored); got != wantPresent {
			rt.Fatalf("authored presence = %v, want %v (ownership=%v signals=%v)", got, wantPresent, ownershipProven, finalSignals)
		}
		wantCount := origAuthoredCount
		if ownershipProven && !origHasAuthored {
			wantCount++
		}
		if gotCount := legacyCountString(finalSignals, kbwire.SignalAuthored); gotCount != wantCount {
			rt.Fatalf("authored count = %d, want %d (signals=%v)", gotCount, wantCount, finalSignals)
		}

		// Re-decode the patched record and apply again: no further change.
		b, err := json.Marshal(raw)
		if err != nil {
			rt.Fatal(err)
		}
		var patched Item
		if err := json.Unmarshal(b, &patched); err != nil {
			rt.Fatal(err)
		}
		if again := legacyItemReconcileUpdates(&patched); again != nil {
			rt.Fatalf("second pass produced updates %#v on %+v", again, patched)
		}
	})
}

func legacyJSONEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

func legacyContainsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func legacyCountString(xs []string, want string) int {
	n := 0
	for _, x := range xs {
		if x == want {
			n++
		}
	}
	return n
}

// Observed-time filtering keeps exactly the entries whose max(updated, first
// seen) lies in [since, until), and orders them newest first with the source
// update time as the stable tie breaker. Entries without a first-seen time fall
// back to their update time.
func TestObservedRecentEntriesRapidWindowAndOrder(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "entries")
		entries := make([]Entry, 0, n)
		updated := make([]time.Time, n)
		seen := make([]time.Time, n)
		for i := 0; i < n; i++ {
			u := base.Add(time.Duration(rapid.IntRange(-30, 30).Draw(rt, "updated_h")) * time.Hour)
			s := base.Add(time.Duration(rapid.IntRange(-30, 30).Draw(rt, "seen_h")) * time.Hour)
			if rapid.Bool().Draw(rt, "no_seen") {
				s = time.Time{}
			}
			updated[i], seen[i] = u, s
			entries = append(entries, Entry{Kind: KindDoc, ID: "doc-" + strconv.Itoa(i), Updated: u, Seen: s})
		}
		since := base.Add(time.Duration(rapid.IntRange(-30, 10).Draw(rt, "since_h")) * time.Hour)
		var until time.Time
		if rapid.Bool().Draw(rt, "has_until") {
			until = base.Add(time.Duration(rapid.IntRange(-10, 30).Draw(rt, "until_h")) * time.Hour)
		}

		got := ObservedRecentEntries(entries, since, until)

		want := make([]Entry, 0)
		for _, en := range entries {
			at := EntryObservedAt(en)
			if at.Before(since) {
				continue
			}
			if !until.IsZero() && !at.Before(until) {
				continue
			}
			want = append(want, en)
		}
		if len(got) != len(want) {
			rt.Fatalf("kept %d entries, want %d (since=%v until=%v)", len(got), len(want), since, until)
		}
		for _, en := range got {
			at := EntryObservedAt(en)
			if at.Before(since) || (!until.IsZero() && !at.Before(until)) {
				rt.Fatalf("entry %s outside window: %v", en.ID, at)
			}
		}
		for i := 1; i < len(got); i++ {
			a, b := got[i-1], got[i]
			aa, bb := EntryObservedAt(a), EntryObservedAt(b)
			if aa.Before(bb) {
				rt.Fatalf("order wrong at %d: %v before %v", i, aa, bb)
			}
			if aa.Equal(bb) && a.Updated.Before(b.Updated) {
				rt.Fatalf("tie order wrong at %d: %v before %v", i, a.Updated, b.Updated)
			}
		}
		// The returned slice must not alias the caller's slice.
		if len(got) > 0 {
			got[0].ID = "mutated"
			if entries[0].ID == "mutated" {
				rt.Fatal("result aliases the input slice")
			}
		}
	})
}
