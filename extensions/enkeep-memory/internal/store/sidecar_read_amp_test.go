package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// buildEvidenceHeavySplitStore creates many entries whose evidence rows exceed
// one sparse block so point lookups cross multiple blocks.
func buildEvidenceHeavySplitStore(t *testing.T, n int) (string, []*entry.Entry) {
	t.Helper()
	ents := make([]*entry.Entry, 0, n)
	for i := 0; i < n; i++ {
		id := "synth-ev-" + itoa(i)
		ev := make([]entry.Evidence, 0, 3)
		for j := 0; j < 3; j++ {
			ev = append(ev, entry.Evidence{
				Source:    entry.SrcChat,
				Ref:       "chats/synth-" + itoa(i) + "-" + itoa(j),
				Day:       "2026-12-20",
				N:         j + 1,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Synthetic evidence row " + itoa(i) + "/" + itoa(j),
			})
		}
		ents = append(ents, &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic entry " + itoa(i), First: "2026-12-01", Last: "2026-12-20",
			Count: 3, Evidence: ev,
			ActiveDays: []string{"2026-12-01", "2026-12-20"},
			Pitfall:    "Initial pitfall " + itoa(i),
			MemberSummary: &entry.MemberSummary{
				Resolved:          i + 1,
				DeadMembers:       []string{"dead-" + itoa(i)},
				ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			},
		})
	}
	return buildLazyTestSplitStore(t, ents), ents
}

func openLazyServe(t *testing.T, dir string) *Store {
	t.Helper()
	st, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestEvidenceLookupWindowStaysWithinOneBlock verifies the read window
// is bounded by the sparse block span and results equal a full-file reference.
func TestEvidenceLookupWindowStaysWithinOneBlock(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 90)
	st := openLazyServe(t, dir)
	es := st.S.evSidecar
	if es == nil {
		t.Fatal("evidence sidecar missing")
	}
	if err := es.ensureLazy(); err != nil {
		t.Fatalf("ensureLazy: %v", err)
	}
	if len(es.sparse) < 2 {
		t.Fatalf("want multiple sparse blocks, got %d", len(es.sparse))
	}
	es.ioMu.RLock()
	maxWindow := int64(0)
	for i, ref := range es.sparse {
		end := es.sortedBytes
		if i+1 < len(es.sparse) {
			end = es.sparse[i+1].Off
		}
		if w := end - ref.Off; w > maxWindow {
			maxWindow = w
		}
	}
	gen := es.gen
	es.ioMu.RUnlock()
	if maxWindow <= 0 {
		t.Fatal("no block window computed")
	}

	// Reference: full sequential load of the generation.
	ref := map[string][]entry.Evidence{}
	if _, err := loadEvidenceSidecar(dir, gen, -1, func(id string, ev []entry.Evidence) {
		ref[id] = ev
	}); err != nil {
		t.Fatalf("reference load: %v", err)
	}

	for _, e := range ents {
		got, ok, err := es.lookup(e.ID)
		if err != nil || !ok {
			t.Fatalf("lookup %s ok=%v err=%v", e.ID, ok, err)
		}
		want := ref[e.ID]
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("lookup %s mismatch vs full scan (got %d rows, want %d)", e.ID, len(got), len(want))
		}
		if w := es.lastWindowBytes.Load(); w > maxWindow {
			t.Fatalf("read window %d exceeds block window %d for %s", w, maxWindow, e.ID)
		}
	}
	// Missing id in the sorted region must also stay within a block.
	if _, ok, err := es.lookup("synth-ev-zz-missing"); err != nil || ok {
		t.Fatalf("missing id ok=%v err=%v", ok, err)
	}
	if w := es.lastWindowBytes.Load(); w > maxWindow {
		t.Fatalf("missing-id window %d exceeds block %d", w, maxWindow)
	}
}

// TestReadThroughCacheSingleReadPerIDAllFourDomains verifies evidence,
// member_summary, cold_fields, and quotes all share one readCache budget and
// serve repeated reads with zero additional sidecar reads.
func TestReadThroughCacheSingleReadPerIDAllFourDomains(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 20)
	// Also write a real quotes-v3.jsonl sidecar and attach it to the store.
	quotePath := filepath.Join(dir, QuotesSidecarFile)
	qRef := entry.QuoteRefFor("Synthetic external quote text")
	qRec, err := json.Marshal(QuoteRecord{K: qRef, Q: "Synthetic external quote text"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(quotePath, append(qRec, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	st := openLazyServe(t, dir)
	st.S.AttachQuoteSidecar(quotePath)
	state := st.S

	// First pass populates all four domains through the shared cache.
	for _, e := range ents {
		live := state.Entries[e.ID]
		if ev := state.EntryEvidence(live); len(ev) != 3 {
			t.Fatalf("evidence missing for %s: len=%d", e.ID, len(ev))
		}
		if ms := state.MemberSummaryOf(live); ms == nil || ms.Resolved == 0 {
			t.Fatalf("member summary missing for %s: %+v", e.ID, ms)
		}
		if pit, _ := state.EntryPitfallFix(live); pit == "" {
			t.Fatalf("cold field pitfall missing for %s", e.ID)
		}
	}
	if q := state.QuoteOf(entry.Evidence{QuoteRef: qRef}); q != "Synthetic external quote text" {
		t.Fatalf("quote lookup = %q, want synthetic quote", q)
	}

	evReads1 := state.evSidecar.ReadCount()
	msReads1 := state.msSidecar.ReadCount()
	hotReads1 := state.hotSidecar.ReadCount()
	if evReads1 == 0 || msReads1 == 0 || hotReads1 == 0 {
		t.Fatalf("expected sidecar reads on first pass: ev=%d ms=%d hot=%d", evReads1, msReads1, hotReads1)
	}
	hitsBefore := state.ServeReadCacheStats().Hits

	// Second pass must hit the shared readCache for all four domains with zero extra sidecar reads.
	for _, e := range ents {
		live := state.Entries[e.ID]
		if ev := state.EntryEvidence(live); len(ev) != 3 {
			t.Fatalf("cached evidence mismatch for %s", e.ID)
		}
		if ms := state.MemberSummaryOf(live); ms == nil || ms.Resolved == 0 {
			t.Fatalf("cached member summary mismatch for %s", e.ID)
		}
		if pit, _ := state.EntryPitfallFix(live); pit == "" {
			t.Fatalf("cached cold field mismatch for %s", e.ID)
		}
	}
	if q := state.QuoteOf(entry.Evidence{QuoteRef: qRef}); q != "Synthetic external quote text" {
		t.Fatalf("cached quote mismatch: %q", q)
	}

	if state.evSidecar.ReadCount() != evReads1 {
		t.Fatalf("evidence second pass added reads: %d -> %d", evReads1, state.evSidecar.ReadCount())
	}
	if state.msSidecar.ReadCount() != msReads1 {
		t.Fatalf("member summary second pass added reads: %d -> %d", msReads1, state.msSidecar.ReadCount())
	}
	if state.hotSidecar.ReadCount() != hotReads1 {
		t.Fatalf("hot cold-fields second pass added reads: %d -> %d", hotReads1, state.hotSidecar.ReadCount())
	}
	stats := state.ServeReadCacheStats()
	if stats.Hits <= hitsBefore || stats.Bytes <= 0 || stats.Bytes > ServeReadCacheMaxBytes {
		t.Fatalf("unexpected shared cache stats: %+v", stats)
	}
}

// TestSameGenAppendEvictsReadCacheForAllSidecars verifies that updating or
// deleting entries via real Save() same-generation appends evicts stale entries
// from the shared readCache across evidence, hot (cold_fields), and member_summary.
func TestSameGenAppendEvictsReadCacheForAllSidecars(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 12)
	st := openLazyServe(t, dir)

	idUpdate := "synth-ev-1"
	idDelete := "synth-ev-2"

	// Warm the shared readCache on the initial published snapshot.
	st.Lock()
	snap1 := st.ReadServeProjection(time.Now())
	st.Unlock()

	if ev := snap1.EntryEvidence(snap1.Entries[idUpdate]); len(ev) != 3 {
		t.Fatalf("initial evidence len = %d, want 3", len(ev))
	}
	if ms := snap1.MemberSummaryOf(snap1.Entries[idUpdate]); ms == nil || ms.Resolved != 2 {
		t.Fatalf("initial member summary = %+v", ms)
	}
	if pit, _ := snap1.EntryPitfallFix(snap1.Entries[idUpdate]); pit != "Initial pitfall 1" {
		t.Fatalf("initial pitfall = %q", pit)
	}
	if ev := snap1.EntryEvidence(snap1.Entries[idDelete]); len(ev) != 3 {
		t.Fatalf("initial delete-target evidence len = %d, want 3", len(ev))
	}

	evGenBefore := st.S.evSidecar.currentGen()
	hotGenBefore := st.S.hotSidecar.currentGen()
	msGenBefore := st.S.msSidecar.currentGen()

	// Mutate one entry and delete another, then Save() (same-generation append).
	st.Lock()
	e := st.MutateEntry(idUpdate)
	e.Evidence = append(e.Evidence, entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/updated", Day: "2026-12-25", N: 9,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		Quote: "Updated evidence row",
	})
	e.Pitfall = "Updated pitfall 1"
	e.MemberSummary = &entry.MemberSummary{
		Resolved:          99,
		DeadMembers:       []string{"dead-updated"},
		ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
	}
	delete(st.S.Entries, idDelete)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save after mutate/delete: %v", err)
	}
	// Dehydrate and publish a fresh snapshot sharing the same readCache.
	snap2 := st.ReadServeProjection(time.Now())
	st.Unlock()

	// Confirm the test exercised same-generation append (no compaction).
	if st.S.evSidecar.currentGen() != evGenBefore ||
		st.S.hotSidecar.currentGen() != hotGenBefore ||
		st.S.msSidecar.currentGen() != msGenBefore {
		t.Fatalf("expected same-gen append; gens ev=%d->%d hot=%d->%d ms=%d->%d",
			evGenBefore, st.S.evSidecar.currentGen(),
			hotGenBefore, st.S.hotSidecar.currentGen(),
			msGenBefore, st.S.msSidecar.currentGen())
	}

	// The updated entry must not serve stale cached values from the shared readCache.
	if _, ok := snap2.readCacheGet(ReadCacheEvidence, evGenBefore, idUpdate); ok {
		t.Fatal("stale evidence cache entry survived same-gen append")
	}
	if _, ok := snap2.readCacheGet(ReadCacheColdFields, hotGenBefore, idUpdate); ok {
		t.Fatal("stale cold_fields cache entry survived same-gen append")
	}
	if _, ok := snap2.readCacheGet(ReadCacheMemberSummary, msGenBefore, idUpdate); ok {
		t.Fatal("stale member_summary cache entry survived same-gen append")
	}
	if _, ok := snap2.readCacheGet(ReadCacheEvidence, evGenBefore, idDelete); ok {
		t.Fatal("deleted entry evidence cache survived same-gen append")
	}

	// Reading through the fresh snapshot returns the updated data on disk.
	gotEv := snap2.EntryEvidence(snap2.Entries[idUpdate])
	if len(gotEv) != 4 || gotEv[3].Quote != "Updated evidence row" {
		t.Fatalf("updated evidence mismatch: %+v", gotEv)
	}
	gotMS := snap2.MemberSummaryOf(snap2.Entries[idUpdate])
	if gotMS == nil || gotMS.Resolved != 99 {
		t.Fatalf("updated member summary mismatch: %+v", gotMS)
	}
	if gotPit, _ := snap2.EntryPitfallFix(snap2.Entries[idUpdate]); gotPit != "Updated pitfall 1" {
		t.Fatalf("updated pitfall = %q, want Updated pitfall 1", gotPit)
	}
}

// TestAcquireServeTransientNeverStreamsWholeFiles verifies taking the
// lease and reading entries must not trigger streamAll on the sidecars.
func TestAcquireServeTransientNeverStreamsWholeFiles(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 10)
	st := openLazyServe(t, dir)
	release := st.S.AcquireServeTransient()
	defer release()

	for _, id := range []string{"synth-ev-0", "synth-ev-1", "synth-ev-2"} {
		e := st.S.Entries[id]
		_ = st.S.EntryEvidence(e)
	}
	if got := st.S.hotSidecar.streamAllCalls.Load(); got != 0 {
		t.Fatalf("hot streamAll calls = %d, want 0", got)
	}
	if got := st.S.msSidecar.streamAllCalls.Load(); got != 0 {
		t.Fatalf("member-summary streamAll calls = %d, want 0", got)
	}
	release()
}

// TestEvidencePersistentFDAndIncrementalTail verifies point lookups reuse one
// reader fd, real same-generation appends fold new tail bytes without reopening
// the fd, and Store.Close releases the persistent fd.
func TestEvidencePersistentFDAndIncrementalTail(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 10)
	st, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	es := st.S.evSidecar
	if _, _, err := es.lookup(ents[0].ID); err != nil {
		t.Fatal(err)
	}
	opens := es.OpenCount()
	if opens != 1 {
		t.Fatalf("initial opens = %d, want 1", opens)
	}
	if es.dataFile == nil {
		t.Fatal("persistent reader fd missing")
	}

	// Real write through Store.Save appends a new record to the same generation.
	newID := "synth-ev-tail-new"
	st.Lock()
	st.PutNewEntry(&entry.Entry{
		ID: newID, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Appended tail entry", First: "2026-12-25", Last: "2026-12-25", Count: 2,
		ActiveDays: []string{"2026-12-25"},
		Pitfall:    "Appended pitfall",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/tail-1", Day: "2026-12-25", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "tail quote 1"},
			{Source: entry.SrcChat, Ref: "chats/tail-2", Day: "2026-12-25", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "tail quote 2"},
		},
		MemberSummary: &entry.MemberSummary{Resolved: 7, ColdClaimsVersion: entry.ColdClaimsSummaryVersion},
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save new tail entry: %v", err)
	}
	st.Unlock()

	got, ok, err := es.lookup(newID)
	if err != nil || !ok || len(got) != 2 {
		t.Fatalf("incremental tail lookup ok=%v len=%d err=%v", ok, len(got), err)
	}
	if es.OpenCount() != opens {
		t.Fatalf("reopened fd after append: opens %d -> %d", opens, es.OpenCount())
	}
	if es.dataFile == nil {
		t.Fatal("reader fd dropped after incremental scan")
	}

	// Store.Close must close evidenceSidecar's persistent reader fd.
	if err := st.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
	es.lazyMu.Lock()
	closedFD := es.dataFile == nil
	es.lazyMu.Unlock()
	if !closedFD {
		t.Fatal("Store.Close left evidenceSidecar.dataFile open")
	}
}

// TestEntrySidecarsKeepFDAndReadRealAppendedTail verifies hot-entry and
// member-summary sidecars retain their persistent reader fds across a real
// Save() append and incrementally read back the newly appended records.
func TestEntrySidecarsKeepFDAndReadRealAppendedTail(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 10)
	st := openLazyServe(t, dir)

	hs := st.S.hotSidecar
	ms := st.S.msSidecar
	if _, _, err := hs.lookup(ents[0].ID); err != nil {
		t.Fatalf("hot lookup: %v", err)
	}
	if _, _, err := ms.lookup(ents[0].ID); err != nil {
		t.Fatalf("ms lookup: %v", err)
	}
	if hs.dataFile == nil || len(hs.blocks) == 0 || ms.dataFile == nil {
		t.Fatal("sidecar reader fds or blocks missing")
	}
	hotOpens := hs.OpenCount()
	msOpens := ms.OpenCount()

	// Real Save() appends a new entry to both hot and member-summary sidecars.
	newID := "synth-entry-tail-real"
	st.Lock()
	st.PutNewEntry(&entry.Entry{
		ID: newID, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Real appended entry", First: "2026-12-25", Last: "2026-12-25", Count: 1,
		Pitfall:       "Real tail pitfall",
		MemberSummary: &entry.MemberSummary{Resolved: 42, ColdClaimsVersion: entry.ColdClaimsSummaryVersion},
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	st.Unlock()

	gotHot, ok, err := hs.lookup(newID)
	if err != nil || !ok || gotHot == nil || gotHot.Pitfall != "Real tail pitfall" {
		t.Fatalf("hot incremental tail lookup failed: got=%+v ok=%v err=%v", gotHot, ok, err)
	}
	gotMS, ok, err := ms.lookup(newID)
	if err != nil || !ok || gotMS == nil || gotMS.Resolved != 42 {
		t.Fatalf("ms incremental tail lookup failed: got=%+v ok=%v err=%v", gotMS, ok, err)
	}
	if hs.OpenCount() != hotOpens {
		t.Fatalf("hot sidecar reopened fd on append: %d -> %d", hotOpens, hs.OpenCount())
	}
	if ms.OpenCount() != msOpens {
		t.Fatalf("ms sidecar reopened fd on append: %d -> %d", msOpens, ms.OpenCount())
	}
}

// TestSidecarTailScanPartialLineDoesNotAdvancePastParsed verifies that when an
// incomplete (non-newline-terminated) tail fragment is encountered, tailScanned
// advances only to the end of the last complete line and picks up the line once
// completed.
func TestSidecarTailScanPartialLineDoesNotAdvancePastParsed(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 4)
	st := openLazyServe(t, dir)
	es := st.S.evSidecar
	if err := es.ensureLazy(); err != nil {
		t.Fatal(err)
	}

	fullRec := evidenceRecord{
		ID: "synth-partial-id",
		Ev: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/p", Day: "2026-12-25", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "completed quote"}},
	}
	line, err := json.Marshal(fullRec)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	half := len(line) / 2

	path := evidenceGenPath(dir, es.gen)
	es.ioMu.Lock()
	baseSize := es.size
	wf, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	if _, err := wf.Write(line[:half]); err != nil {
		_ = wf.Close()
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	_ = wf.Close()
	es.size = baseSize + int64(half)
	es.ioMu.Unlock()

	if _, ok, err := es.lookup("synth-partial-id"); err != nil || ok {
		t.Fatalf("partial line lookup ok=%v err=%v, want false, nil", ok, err)
	}
	es.lazyMu.Lock()
	scannedAfterHalf := es.tailScanned
	es.lazyMu.Unlock()
	if scannedAfterHalf != baseSize {
		t.Fatalf("tailScanned advanced past partial line: got %d, want %d", scannedAfterHalf, baseSize)
	}

	// Write the second half including '\n'; the next lookup must now parse the full line.
	es.ioMu.Lock()
	wf, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	if _, err := wf.Write(line[half:]); err != nil {
		_ = wf.Close()
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	_ = wf.Close()
	es.size = baseSize + int64(len(line))
	es.ioMu.Unlock()

	got, ok, err := es.lookup("synth-partial-id")
	if err != nil || !ok || len(got) != 1 || got[0].Quote != "completed quote" {
		t.Fatalf("completed line lookup failed: got=%+v ok=%v err=%v", got, ok, err)
	}
}

// TestConcurrentReadFillVsSameGenAppendAndDelete deterministically interleaves
// a reader that has already decoded the old record (still inside ioMu.RLock
// right before filling readCache) with a concurrent writer performing a real
// Store.Save() same-generation update and deletion across evidence, hot-entry
// (cold_fields), and member-summary sidecars. Because cache fill happens under
// ioMu.RLock, the writer's eviction always runs after any in-flight fill and no
// stale or deleted value can survive in readCache.
func TestConcurrentReadFillVsSameGenAppendAndDelete(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 12)
	st := openLazyServe(t, dir)

	idUpdate := "synth-ev-3"
	idDelete := "synth-ev-4"

	evGenBefore := st.S.evSidecar.currentGen()
	hotGenBefore := st.S.hotSidecar.currentGen()
	msGenBefore := st.S.msSidecar.currentGen()

	// Publish a snapshot with empty readCache for the target IDs.
	st.Lock()
	snapBefore := st.ReadServeProjection(time.Now())
	st.Unlock()

	// Gate: pause readers right before cache fill inside ioMu.RLock across all
	// three sidecars, start a real Store.Save() updating idUpdate and deleting
	// idDelete while readers still hold ioMu.RLock, then release readers so
	// they fill old values and drop ioMu.RLock, letting Save() proceed to write
	// and evict.
	var entered sync.WaitGroup
	entered.Add(6) // 2 IDs x 3 sidecars
	releaseReaders := make(chan struct{})

	installHook := func(set func(func(string))) {
		var hitUpdate, hitDelete atomic.Bool
		set(func(id string) {
			switch id {
			case idUpdate:
				if hitUpdate.CompareAndSwap(false, true) {
					entered.Done()
					<-releaseReaders
				}
			case idDelete:
				if hitDelete.CompareAndSwap(false, true) {
					entered.Done()
					<-releaseReaders
				}
			}
		})
	}
	installHook(func(fn func(string)) { st.S.evSidecar.testBeforeCachePut = fn })
	installHook(func(fn func(string)) { st.S.hotSidecar.testBeforeCachePut = fn })
	installHook(func(fn func(string)) { st.S.msSidecar.testBeforeCachePut = fn })
	defer func() {
		st.S.evSidecar.testBeforeCachePut = nil
		st.S.hotSidecar.testBeforeCachePut = nil
		st.S.msSidecar.testBeforeCachePut = nil
	}()

	var readersWG sync.WaitGroup
	for _, id := range []string{idUpdate, idDelete} {
		e := snapBefore.Entries[id]
		readersWG.Add(3)
		go func(ent *entry.Entry) {
			defer readersWG.Done()
			_ = snapBefore.EntryEvidence(ent)
		}(e)
		go func(ent *entry.Entry) {
			defer readersWG.Done()
			_, _ = snapBefore.EntryPitfallFix(ent)
		}(e)
		go func(ent *entry.Entry) {
			defer readersWG.Done()
			_ = snapBefore.MemberSummaryOf(ent)
		}(e)
	}

	// Wait until all 6 readers have decoded the old value and are paused right
	// before readCache.put inside ioMu.RLock.
	entered.Wait()

	writerStarted := make(chan struct{})
	writerErr := make(chan error, 1)
	go func() {
		st.Lock()
		defer st.Unlock()
		e := st.MutateEntry(idUpdate)
		e.Evidence = append(e.Evidence, entry.Evidence{
			Source: entry.SrcChat, Ref: "chats/race-upd", Day: "2026-12-25", N: 11,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
			Quote: "Concurrent updated quote",
		})
		e.Pitfall = "Concurrent updated pitfall"
		e.MemberSummary = &entry.MemberSummary{
			Resolved:          777,
			DeadMembers:       []string{"dead-race"},
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
		}
		delete(st.S.Entries, idDelete)
		close(writerStarted)
		writerErr <- st.Save()
	}()

	// Let the writer enter Save() and reach sidecar ioMu.Lock() contention.
	<-writerStarted
	time.Sleep(25 * time.Millisecond)

	// Unblock readers so they execute readCache.put(old) under ioMu.RLock and
	// release ioMu.RLock; the writer then completes same-gen append + evict.
	close(releaseReaders)
	readersWG.Wait()
	if err := <-writerErr; err != nil {
		t.Fatalf("concurrent Save(): %v", err)
	}

	// Confirm same-generation append (no compaction).
	if st.S.evSidecar.currentGen() != evGenBefore ||
		st.S.hotSidecar.currentGen() != hotGenBefore ||
		st.S.msSidecar.currentGen() != msGenBefore {
		t.Fatalf("expected same-gen append; gens ev=%d->%d hot=%d->%d ms=%d->%d",
			evGenBefore, st.S.evSidecar.currentGen(),
			hotGenBefore, st.S.hotSidecar.currentGen(),
			msGenBefore, st.S.msSidecar.currentGen())
	}

	st.Lock()
	snapAfter := st.ReadServeProjection(time.Now())
	st.Unlock()

	// No stale old value may remain cached for either the updated or deleted ID.
	if _, ok := snapAfter.readCacheGet(ReadCacheEvidence, evGenBefore, idUpdate); ok {
		t.Fatal("stale evidence cache survived concurrent read-fill vs append")
	}
	if _, ok := snapAfter.readCacheGet(ReadCacheColdFields, hotGenBefore, idUpdate); ok {
		t.Fatal("stale cold_fields cache survived concurrent read-fill vs append")
	}
	if _, ok := snapAfter.readCacheGet(ReadCacheMemberSummary, msGenBefore, idUpdate); ok {
		t.Fatal("stale member_summary cache survived concurrent read-fill vs append")
	}
	if _, ok := snapAfter.readCacheGet(ReadCacheEvidence, evGenBefore, idDelete); ok {
		t.Fatal("deleted evidence cache survived concurrent read-fill vs delete")
	}
	if _, ok := snapAfter.readCacheGet(ReadCacheColdFields, hotGenBefore, idDelete); ok {
		t.Fatal("deleted cold_fields cache survived concurrent read-fill vs delete")
	}
	if _, ok := snapAfter.readCacheGet(ReadCacheMemberSummary, msGenBefore, idDelete); ok {
		t.Fatal("deleted member_summary cache survived concurrent read-fill vs delete")
	}

	// Subsequent reads must observe the new values for idUpdate and absence for idDelete.
	gotEv := snapAfter.EntryEvidence(snapAfter.Entries[idUpdate])
	if len(gotEv) != 4 || gotEv[3].Quote != "Concurrent updated quote" {
		t.Fatalf("updated evidence = %+v", gotEv)
	}
	if gotPit, _ := snapAfter.EntryPitfallFix(snapAfter.Entries[idUpdate]); gotPit != "Concurrent updated pitfall" {
		t.Fatalf("updated pitfall = %q", gotPit)
	}
	if gotMS := snapAfter.MemberSummaryOf(snapAfter.Entries[idUpdate]); gotMS == nil || gotMS.Resolved != 777 {
		t.Fatalf("updated member summary = %+v", gotMS)
	}
	if snapAfter.Entries[idDelete] != nil {
		t.Fatal("deleted entry still present in snapshot")
	}
	if _, ok, err := st.S.evSidecar.lookup(idDelete); err != nil || ok {
		t.Fatalf("deleted evidence still present in sidecar: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.S.hotSidecar.lookup(idDelete); err != nil || ok {
		t.Fatalf("deleted hot entry still present in sidecar: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.S.msSidecar.lookup(idDelete); err != nil || ok {
		t.Fatalf("deleted member summary still present in sidecar: ok=%v err=%v", ok, err)
	}
}

// TestWriterMutateEntryDoesNotShareOrPoisonReadCache verifies that when a lazy
// entry is hydrated for writing via MutateEntry and mutated in place on both
// MemberSummary and Evidence[0] while an online snapshot reads concurrently:
//  1. -race detects no data race,
//  2. online reads always see the old committed values, and
//  3. abandoning the uncommitted mutation (without Save) leaves subsequent
//     online reads seeing the old committed values.
func TestWriterMutateEntryDoesNotShareOrPoisonReadCache(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 8)
	st := openLazyServe(t, dir)

	targetID := "synth-ev-1"
	st.Lock()
	snap := st.ReadServeProjection(time.Now())
	st.Unlock()

	wantQuote0 := "Synthetic evidence row 1/0"
	wantResolved := 2
	wantDead0 := "dead-1"

	// Hydrate for writing via MutateEntry while readCache is cold.
	st.Lock()
	writable := st.MutateEntry(targetID)
	if writable == nil || writable.MemberSummary == nil || len(writable.Evidence) < 3 {
		st.Unlock()
		t.Fatalf("MutateEntry did not hydrate target: %+v", writable)
	}

	// Mutate MemberSummary and Evidence[0] in place concurrently with online reads
	// on the published snapshot (no Save; simulating an in-flight/aborted write).
	var wg sync.WaitGroup
	readErr := make(chan string, 1)
	reportErr := func(msg string) {
		select {
		case readErr <- msg:
		default:
		}
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			writable.Evidence[0].Quote = "UNCOMMITTED-DIRTY-QUOTE-" + itoa(i)
			writable.MemberSummary.Resolved = 9000 + i
			writable.MemberSummary.DeadMembers[0] = "UNCOMMITTED-DEAD-" + itoa(i)
		}
	}()
	go func() {
		defer wg.Done()
		ent := snap.Entries[targetID]
		for i := 0; i < 200; i++ {
			ev := snap.EntryEvidence(ent)
			if len(ev) != 3 || ev[0].Quote != wantQuote0 {
				reportErr("online EntryEvidence observed dirty quote: " + ev[0].Quote)
				return
			}
			ms := snap.MemberSummaryOf(ent)
			if ms == nil || ms.Resolved != wantResolved || len(ms.DeadMembers) == 0 || ms.DeadMembers[0] != wantDead0 {
				reportErr("online MemberSummaryOf observed dirty member summary")
				return
			}
		}
	}()
	wg.Wait()
	st.Unlock()

	select {
	case msg := <-readErr:
		t.Fatal(msg)
	default:
	}

	// Abandon the uncommitted mutation (never calling Save): subsequent online
	// reads on the snapshot must still return the old committed values.
	ent := snap.Entries[targetID]
	if ev := snap.EntryEvidence(ent); len(ev) != 3 || ev[0].Quote != wantQuote0 {
		t.Fatalf("after abandoning mutation, EntryEvidence returned %q, want %q", ev[0].Quote, wantQuote0)
	}
	if ms := snap.MemberSummaryOf(ent); ms == nil || ms.Resolved != wantResolved || len(ms.DeadMembers) == 0 || ms.DeadMembers[0] != wantDead0 {
		t.Fatalf("after abandoning mutation, MemberSummaryOf returned %+v", ms)
	}
}

// TestWriterHydrationDoesNotPopulateReadCache verifies that writer hydration
// paths (MutateEntry, HydrateEntryFullLocked, HydrateEntryEvidenceLocked) leave
// readCache entry count completely unchanged.
func TestWriterHydrationDoesNotPopulateReadCache(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 8)
	st := openLazyServe(t, dir)

	st.Lock()
	snap := st.ReadServeProjection(time.Now())
	st.Unlock()

	// Seed one unrelated entry via the online read path so we verify count is
	// unchanged (not just zero-to-zero).
	_ = snap.EntryEvidence(snap.Entries["synth-ev-0"])
	before := snap.ServeReadCacheStats().Entries
	if before != 1 {
		t.Fatalf("expected 1 cached entry after online read, got %d", before)
	}

	st.Lock()
	_ = st.MutateEntry("synth-ev-1")
	st.HydrateEntryFullLocked("synth-ev-2")
	st.HydrateEntryEvidenceLocked("synth-ev-3")
	st.Unlock()

	after := snap.ServeReadCacheStats().Entries
	if after != before {
		t.Fatalf("writer hydration changed readCache entries: %d -> %d", before, after)
	}
}

// TestPrefetchEvidenceBatchConcurrentWithSameGenAppend deterministically
// interleaves PrefetchEvidenceTransient (batch fill under ioMu.RLock) with a
// real concurrent Store.Save() same-generation append updating one of the
// prefetched IDs. Subsequent reads must observe the newly appended evidence.
func TestPrefetchEvidenceBatchConcurrentWithSameGenAppend(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 12)
	st := openLazyServe(t, dir)

	idTarget := "synth-ev-5"
	idPeer := "synth-ev-6"
	evGenBefore := st.S.evSidecar.currentGen()

	st.Lock()
	snapBefore := st.ReadServeProjection(time.Now())
	st.Unlock()
	relTransient := snapBefore.AcquireServeTransient()
	defer relTransient()

	entered := make(chan struct{})
	releasePrefetch := make(chan struct{})
	var hit atomic.Bool
	st.S.evSidecar.testBeforeCachePut = func(id string) {
		if id == idTarget && hit.CompareAndSwap(false, true) {
			close(entered)
			<-releasePrefetch
		}
	}
	defer func() { st.S.evSidecar.testBeforeCachePut = nil }()

	prefetchDone := make(chan struct{})
	go func() {
		defer close(prefetchDone)
		snapBefore.PrefetchEvidenceTransient([]string{idTarget, idPeer})
	}()

	// Wait until batch prefetch has decoded old rows and paused right before
	// readCache.put inside ioMu.RLock.
	<-entered

	writerStarted := make(chan struct{})
	writerErr := make(chan error, 1)
	go func() {
		st.Lock()
		defer st.Unlock()
		e := st.MutateEntry(idTarget)
		e.Evidence = append(e.Evidence, entry.Evidence{
			Source: entry.SrcChat, Ref: "chats/batch-race", Day: "2026-12-25", N: 12,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
			Quote: "Batch race updated quote",
		})
		close(writerStarted)
		writerErr <- st.Save()
	}()

	<-writerStarted
	time.Sleep(25 * time.Millisecond)

	// Unblock batch prefetch so it fills old rows and releases ioMu.RLock; the
	// writer then appends and evicts idTarget under ioMu.Lock.
	close(releasePrefetch)
	<-prefetchDone
	if err := <-writerErr; err != nil {
		t.Fatalf("concurrent Save(): %v", err)
	}
	if st.S.evSidecar.currentGen() != evGenBefore {
		t.Fatalf("expected same-gen append; gen %d -> %d", evGenBefore, st.S.evSidecar.currentGen())
	}

	st.Lock()
	snapAfter := st.ReadServeProjection(time.Now())
	st.Unlock()

	if _, ok := snapAfter.readCacheGet(ReadCacheEvidence, evGenBefore, idTarget); ok {
		t.Fatal("stale evidence cache survived concurrent batch prefetch vs append")
	}
	gotEv := snapAfter.EntryEvidence(snapAfter.Entries[idTarget])
	if len(gotEv) != 4 || gotEv[3].Quote != "Batch race updated quote" {
		t.Fatalf("expected updated evidence after batch race, got %+v", gotEv)
	}
}
