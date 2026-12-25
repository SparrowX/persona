package store

import (
	"testing"
)

// TestDoneIndexInvalidateAfterFlushRebuildsEquivalently covers
// releasing the outermost Done lease flushes the overlay, then the derived
// offset index is dropped and lazily rebuilt with identical lookups.
func TestDoneIndexInvalidateAfterFlushRebuildsEquivalently(t *testing.T) {
	dir := t.TempDir()
	keys := writeReworkDoneFixture(t, dir, "synth-done", 40)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()

	release, err := st.AcquireDone()
	if err != nil {
		t.Fatal(err)
	}
	idx, err := st.ensureDoneIndex()
	if err != nil || idx == nil || len(idx.spans) == 0 {
		t.Fatalf("initial index missing: idx=%v err=%v", idx, err)
	}

	// A committed new Done record joins the overlay and is flushed on release.
	newKey := "synth-done-committed-1"
	st.PutDone(&Done{Key: newKey, Step: "daily", Chat: "chats/synth", Day: "2026-12-24", At: "2026-12-24T10:00:00Z"})
	release()

	// Simulate the post-commit cleanup point in the daily pass.
	st.InvalidateDoneIndex()
	if st.doneIdx != nil {
		t.Fatal("doneIdx still resident after invalidation")
	}

	// Rebuild lazily; every pre-existing key and the flushed key resolve.
	rebuilt, err := st.ensureDoneIndex()
	if err != nil || rebuilt == nil {
		t.Fatalf("rebuild failed: %v", err)
	}
	for _, k := range keys {
		d, ok, err := st.DoneGet(k)
		if err != nil || !ok || d == nil || d.Key != k {
			t.Fatalf("DoneGet(%s) ok=%v err=%v", k, ok, err)
		}
	}
	d, ok, err := st.DoneGet(newKey)
	if err != nil || !ok || d == nil {
		t.Fatalf("flushed key missing after rebuild: ok=%v err=%v", ok, err)
	}

	count := 0
	if err := st.RangeDone(func(d *Done) error {
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != len(keys)+1 {
		t.Fatalf("RangeDone count = %d, want %d", count, len(keys)+1)
	}

	// Invalidating again is idempotent.
	st.InvalidateDoneIndex()
	if st.doneIdx != nil {
		t.Fatal("second invalidation left index resident")
	}
}

// TestDoneIndexInvalidateDoesNotReviveDiscardedOverlay covers an
// uncommitted dirty record discarded before release must not reappear after
// the index is dropped and rebuilt.
func TestDoneIndexInvalidateDoesNotReviveDiscardedOverlay(t *testing.T) {
	dir := t.TempDir()
	keys := writeReworkDoneFixture(t, dir, "synth-discard", 12)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()

	release, err := st.AcquireDone()
	if err != nil {
		t.Fatal(err)
	}
	st.PutDone(&Done{Key: "synth-discard-uncommitted", Step: "daily", Day: "2026-12-24"})
	st.DiscardDirtyDone()
	release()
	st.InvalidateDoneIndex()

	if _, ok, err := st.DoneGet("synth-discard-uncommitted"); err != nil || ok {
		t.Fatalf("discarded key resurfaced: ok=%v err=%v", ok, err)
	}
	for _, k := range keys {
		if _, ok, err := st.DoneGet(k); err != nil || !ok {
			t.Fatalf("committed key %s lost after invalidate: ok=%v err=%v", k, ok, err)
		}
	}
}
