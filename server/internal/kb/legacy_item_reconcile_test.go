package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// writeLegacyItemJSON writes an item record the way older versions stored it:
// the caller supplies only the fields that existed before the current metadata.
func writeLegacyItemJSON(t *testing.T, st *Store, kind, id string, record map[string]any) {
	t.Helper()
	dir := filepath.Join(st.Dir, kind)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readLegacyItemRaw(t *testing.T, st *Store, kind, id string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(st.Dir, kind, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("item %s/%s must stay valid JSON: %v", kind, id, err)
	}
	return out
}

func legacyItemBase(id, title, content string) map[string]any {
	return map[string]any{
		"kind":    KindDoc,
		"id":      id,
		"title":   title,
		"at":      "2026-11-02T08:00:00Z",
		"seen":    "2026-11-02T08:00:00Z",
		"content": content,
	}
}

// A legacy record with a stored body but no body_state gets "complete", and an
// owner-controlled document gets the authored signal the newer sources report.
func TestReconcileLegacyItemMetadataRepairsBodyAndAuthored(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	body := "Synthetic owner-written body with enough words to prove it is stored."

	owned := legacyItemBase("owned-doc", "Owned Note", body)
	owned["source"] = UserWriter
	owned["writer"] = map[string]any{"by": UserWriter, "sum": "sum-1", "at": "2026-11-02T08:00:00Z"}
	owned["locked"] = true
	owned["locked_fields"] = []string{"tags"}
	owned["provenance"] = map[string]any{"tags": map[string]any{"by": UserWriter, "at": "2026-11-02T08:00:00Z"}}
	writeLegacyItemJSON(t, st, KindDoc, "owned-doc", owned)

	writerOwned := legacyItemBase("writer-doc", "Writer Owned", body)
	writerOwned["source"] = "lark"
	writerOwned["writer"] = map[string]any{"by": UserWriter, "sum": "sum-2"}
	writeLegacyItemJSON(t, st, KindDoc, "writer-doc", writerOwned)

	other := legacyItemBase("other-doc", "Other Doc", body)
	other["source"] = "lark"
	writeLegacyItemJSON(t, st, KindDoc, "other-doc", other)

	meeting := map[string]any{
		"kind":    KindMeeting,
		"id":      "legacy-meeting",
		"title":   "Legacy Meeting",
		"content": "Synthetic meeting transcript body.",
	}
	writeLegacyItemJSON(t, st, KindMeeting, "legacy-meeting", meeting)

	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if rep.BodyStatesSet != 4 || rep.AuthoredAdded != 2 || rep.Writes != 4 {
		t.Fatalf("report = %+v, want 4 body states and 2 authored writes", rep)
	}

	for _, id := range []string{"owned-doc", "writer-doc", "other-doc"} {
		it, ok, strictErr := st.ItemStrict(KindDoc, id)
		if strictErr != nil {
			t.Fatalf("read docs/%s: %v", id, strictErr)
		}
		if !ok {
			t.Fatalf("missing docs/%s", id)
		}
		if it.BodyState != kbwire.BodyComplete {
			t.Fatalf("%s body_state = %q, want complete", id, it.BodyState)
		}
		if it.BodyBytes != len(body) {
			t.Fatalf("%s body_bytes = %d, want %d", id, it.BodyBytes, len(body))
		}
		if it.Content != body {
			t.Fatalf("%s content was changed", id)
		}
	}
	ownedIt, _, _ := st.ItemStrict(KindDoc, "owned-doc")
	if !slices.Contains(ownedIt.Signals, kbwire.SignalAuthored) {
		t.Fatalf("owned-doc signals = %v, want authored", ownedIt.Signals)
	}
	if !ownedIt.Locked || !slices.Equal(ownedIt.LockedFields, []string{"tags"}) {
		t.Fatalf("locked fields changed: locked=%v fields=%v", ownedIt.Locked, ownedIt.LockedFields)
	}
	if _, ok := ownedIt.Provenance["tags"]; !ok {
		t.Fatalf("provenance lost: %+v", ownedIt.Provenance)
	}
	if ownedIt.Writer == nil || ownedIt.Writer.By != UserWriter {
		t.Fatalf("writer lost: %+v", ownedIt.Writer)
	}
	otherIt, _, _ := st.ItemStrict(KindDoc, "other-doc")
	if len(otherIt.Signals) != 0 {
		t.Fatalf("unowned doc signals = %v, want none", otherIt.Signals)
	}
	meetingIt, ok, _ := st.ItemStrict(KindMeeting, "legacy-meeting")
	if !ok || meetingIt.BodyState != kbwire.BodyComplete {
		t.Fatalf("meeting body_state = %+v", meetingIt)
	}
}

// Rows that are already correct are not rewritten, and explicit newer metadata
// (body state, source signals, timestamps and ownership) is preserved.
func TestReconcileLegacyItemMetadataPreservesCorrectAndNewerRows(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	// Already correct: no write at all.
	correct := legacyItemBase("correct-doc", "Correct", "Complete stored body.")
	correct["body_state"] = kbwire.BodyComplete
	correct["body_bytes"] = len("Complete stored body.")
	correct["signals"] = []string{kbwire.SignalAuthored}
	correct["writer"] = map[string]any{"by": UserWriter}
	writeLegacyItemJSON(t, st, KindDoc, "correct-doc", correct)

	// Newer explicit body state and signals: neither is overwritten; the missing
	// authored signal is appended without removing the source's viewed signal.
	newer := legacyItemBase("newer-doc", "Newer", "Stored body.")
	newer["body_state"] = kbwire.BodyTruncated
	newer["signals"] = []string{kbwire.SignalViewed}
	newer["writer"] = map[string]any{"by": UserWriter}
	newer["modified_at"] = "2026-11-03T09:00:00Z"
	newer["body_source_updated_at"] = "2026-11-03T09:00:00Z"
	writeLegacyItemJSON(t, st, KindDoc, "newer-doc", newer)

	// An extension writer does not establish owner authorship.
	ext := legacyItemBase("ext-doc", "Extension", "Body.")
	ext["source"] = "synthetic-extension"
	ext["writer"] = map[string]any{"by": "ext:synthetic-extension"}
	writeLegacyItemJSON(t, st, KindDoc, "ext-doc", ext)

	// A record without a body cannot prove completeness, so its body_state stays
	// absent even though ownership evidence lets authored be derived.
	empty := map[string]any{
		"kind": KindDoc, "id": "empty-doc", "title": "Empty",
		"writer": map[string]any{"by": UserWriter},
	}
	writeLegacyItemJSON(t, st, KindDoc, "empty-doc", empty)

	var attempts []string
	st.legacyItemWriteFault = func(kind, id string) error {
		attempts = append(attempts, kind+"/"+id)
		return nil
	}
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.BodyStatesSet != 1 {
		t.Fatalf("body states set = %d, want 1 (the extension-owned doc still has a stored body)", rep.BodyStatesSet)
	}
	if rep.AuthoredAdded != 2 || rep.Writes != 3 {
		t.Fatalf("report = %+v, want authored for newer and empty owner docs and one body repair", rep)
	}
	if slices.Contains(attempts, KindDoc+"/correct-doc") {
		t.Fatalf("already-correct row was rewritten: %v", attempts)
	}

	newerRaw := readLegacyItemRaw(t, st, KindDoc, "newer-doc")
	var state string
	if err := json.Unmarshal(newerRaw["body_state"], &state); err != nil || state != kbwire.BodyTruncated {
		t.Fatalf("explicit body_state overwritten: %q (%v)", state, err)
	}
	var signals []string
	if err := json.Unmarshal(newerRaw["signals"], &signals); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(signals, []string{kbwire.SignalViewed, kbwire.SignalAuthored}) {
		t.Fatalf("signals = %v, want viewed preserved and authored appended", signals)
	}
	if !strings.Contains(string(newerRaw["modified_at"]), "2026-11-03T09:00:00Z") {
		t.Fatalf("modified_at changed: %s", newerRaw["modified_at"])
	}
	if !strings.Contains(string(newerRaw["body_source_updated_at"]), "2026-11-03T09:00:00Z") {
		t.Fatalf("body_source_updated_at changed: %s", newerRaw["body_source_updated_at"])
	}
	if _, ok := newerRaw["content"]; !ok {
		t.Fatal("current content was dropped")
	}

	extIt, _, _ := st.ItemStrict(KindDoc, "ext-doc")
	if slices.Contains(extIt.Signals, kbwire.SignalAuthored) {
		t.Fatalf("extension-owned doc got authored: %v", extIt.Signals)
	}
	emptyIt, _, _ := st.ItemStrict(KindDoc, "empty-doc")
	if emptyIt.BodyState != "" {
		t.Fatalf("empty body got state %q, want none", emptyIt.BodyState)
	}
	if !slices.Contains(emptyIt.Signals, kbwire.SignalAuthored) {
		t.Fatalf("owner doc without body should still derive authored: %v", emptyIt.Signals)
	}
}

// A write failure leaves the completion marker absent; a later start retries,
// and records already repaired are not written again.
func TestReconcileLegacyItemMetadataWriteFailureRetriesWithoutDuplicateWrites(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "first", legacyItemBase("first", "First", "First body."))
	writeLegacyItemJSON(t, st, KindDoc, "second", legacyItemBase("second", "Second", "Second body."))

	failFor := "docs/first"
	var calls []string
	st.legacyItemWriteFault = func(kind, id string) error {
		calls = append(calls, kind+"/"+id)
		if kind+"/"+id == failFor {
			return errors.New("synthetic write failure")
		}
		return nil
	}
	if _, err := e.ReconcileLegacyItemMetadata(context.Background()); err == nil {
		t.Fatal("expected the failed write to fail the pass")
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker must not be written after a failed pass, stat err=%v", err)
	}
	if it, ok, _ := st.ItemStrict(KindDoc, "second"); !ok || it.BodyState != kbwire.BodyComplete {
		t.Fatalf("second record should still be repaired after a sibling failure: %+v", it)
	}

	// Clear only the failure; keep the counting seam installed for the retry.
	failFor = ""
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if rep.BodyStatesSet != 1 || rep.Writes != 1 {
		t.Fatalf("retry report = %+v, want only the failed record written", rep)
	}
	if it, ok, _ := st.ItemStrict(KindDoc, "first"); !ok || it.BodyState != kbwire.BodyComplete {
		t.Fatalf("first record not repaired on retry: %+v", it)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatalf("marker should exist after a clean retry: %v", err)
	}
	// The failed record was attempted twice; the successful sibling exactly once.
	if countCalls(calls, "docs/first") != 2 || countCalls(calls, "docs/second") != 1 {
		t.Fatalf("write attempts = %v", calls)
	}
}

func countCalls(calls []string, want string) int {
	n := 0
	for _, c := range calls {
		if c == want {
			n++
		}
	}
	return n
}

// A malformed or unreadable record is an explicit error, never a completed
// reconciliation; other records still converge.
func TestReconcileLegacyItemMetadataMalformedRecordIsExplicitError(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "good", legacyItemBase("good", "Good", "Good body."))
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("want an explicit error naming broken, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker must not be written with a malformed record: %v", err)
	}
	if it, _, _ := st.ItemStrict(KindDoc, "good"); it == nil || it.BodyState != kbwire.BodyComplete {
		t.Fatalf("good record should still be repaired: %+v", it)
	}

	// Repairing the corrupt file lets the next pass complete and mark success.
	writeLegacyItemJSON(t, st, KindDoc, "broken", legacyItemBase("broken", "Broken", "Fixed body."))
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("retry after repair: %v", err)
	}
	if rep.Writes != 1 {
		t.Fatalf("retry writes = %d, want 1 (the repaired file)", rep.Writes)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatalf("marker missing after clean pass: %v", err)
	}
}

// A current marker makes later starts skip the full scan entirely; records
// added or corrupted afterwards are not touched by the one-time pass.
func TestReconcileLegacyItemMetadataMarkerSkipsRescan(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "legacy", legacyItemBase("legacy", "Legacy", "Body."))
	if _, err := e.ReconcileLegacyItemMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(st.Dir, legacyItemReconcileMarker)
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	var marker legacyItemReconcileMarkerFile
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("marker is not versioned JSON: %v", err)
	}
	if marker.Version != legacyItemReconcileVersion {
		t.Fatalf("marker version = %d, want %d", marker.Version, legacyItemReconcileVersion)
	}
	if marker.CompletedAt.IsZero() {
		t.Fatal("marker lacks completion time")
	}

	// Simulate a restart with a fresh engine over the same directory.
	e2 := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "late", legacyItemBase("late", "Late", "Late body."))
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "corrupt.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := e2.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("marker must skip the scan even with a corrupt file: %v", err)
	}
	if !rep.Skipped || rep.Scanned != 0 || rep.Writes != 0 {
		t.Fatalf("report = %+v, want a zero-scan skip", rep)
	}
	// The marker file must not be rewritten (the pass did nothing).
	raw2, _ := os.ReadFile(markerPath)
	if string(raw2) != string(raw) {
		t.Fatalf("marker changed on a skipped run:\n%s\nvs\n%s", raw2, raw)
	}
}

// Once the marker is gone (or a fresh version asks for another pass), a repeat
// run finds nothing to write and never duplicates a signal or field.
func TestReconcileLegacyItemMetadataRepeatPassIsIdempotent(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	owned := legacyItemBase("doc", "Doc", "Body.")
	owned["source"] = UserWriter
	writeLegacyItemJSON(t, st, KindDoc, "doc", owned)
	if _, err := e.ReconcileLegacyItemMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatal(err)
	}
	var calls int
	st.legacyItemWriteFault = func(kind, id string) error {
		calls++
		return nil
	}
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || rep.Writes != 0 {
		t.Fatalf("repeat pass wrote %d times (report %+v)", calls, rep)
	}
	it, _, _ := st.ItemStrict(KindDoc, "doc")
	authored := 0
	for _, s := range it.Signals {
		if s == kbwire.SignalAuthored {
			authored++
		}
	}
	if authored != 1 {
		t.Fatalf("authored duplicated: %v", it.Signals)
	}
}

func TestLegacyItemReconcileMarkerVersion(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	markerPath := filepath.Join(st.Dir, legacyItemReconcileMarker)
	// An older version marker means the pass is due again.
	old := legacyItemReconcileMarkerFile{Version: legacyItemReconcileVersion - 1, CompletedAt: time.Now()}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(markerPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	writeLegacyItemJSON(t, st, KindDoc, "doc", legacyItemBase("doc", "Doc", "Body."))
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Skipped || rep.Writes != 1 {
		t.Fatalf("older marker should rerun the pass, report=%+v", rep)
	}
	// A future version marker is treated as already done by newer code.
	future := legacyItemReconcileMarkerFile{Version: legacyItemReconcileVersion + 1, CompletedAt: time.Now()}
	raw, _ = json.Marshal(future)
	if err := os.WriteFile(markerPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil || !rep.Skipped {
		t.Fatalf("future marker should skip: rep=%+v err=%v", rep, err)
	}
}

// Ensure the error message names every failing record (explicit, not silent).
func TestReconcileLegacyItemMetadataErrorJoinsIDs(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	for _, id := range []string{"bad-one", "bad-two"} {
		if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, id+".json"), []byte("nope"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, id := range []string{"bad-one", "bad-two"} {
		if !strings.Contains(err.Error(), id) {
			t.Fatalf("error %q missing %q", err.Error(), id)
		}
	}
	if !errors.Is(err, ErrLegacyItemReconcile) && !strings.Contains(fmt.Sprint(err), "legacy item metadata") {
		t.Fatalf("error should carry the pass context: %v", err)
	}
}
