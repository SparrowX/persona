package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

func buildLazyServePageApp(t *testing.T) (*app, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Items = map[string]*store.Item{
		"it-fact-1": {
			ID: "it-fact-1", Class: store.Fact, Claim: "Synthetic fact claim alpha",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
		"it-prac-1": {
			ID: "it-prac-1", Class: store.Practice, Claim: "Synthetic practice claim beta",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
		"it-know-1": {
			ID: "it-know-1", Class: store.Knowledge, Claim: "Synthetic knowledge claim gamma",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
	}
	profileChange, err := json.Marshal(curate.Change{
		Profile: &kbsrc.PersonProfile{
			Facts: []kbsrc.ProfileItem{{Text: "Synthetic engineering lead", Sources: []string{"chats/s1"}}},
		},
	})
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.S.Proposals = []*store.Proposal{
		{
			ID:     "P-CARD-1",
			Kind:   "person_card",
			Status: "pending",
			Risk:   "high",
			Title:  "Synthetic person profile update",
			Detail: "Synthetic detailed rationale",
			Target: "people/synth-1",
			Change: profileChange,
		},
	}
	st.S.Graph = &store.Graph{
		Nodes: map[string]*store.Node{
			"n-1": {ID: "n-1", Type: entry.ScopeProject, Name: "Synthetic Project", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	lazySt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:       true,
		LazyLedgers:        true,
		LazyMemberSummary:  true,
		SlimServeEntries:   true,
		BuildGraphHotIndex: buildServeGraphHotIndex,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lazySt.Close() })

	a := newApp()
	a.c = &curate.Curator{
		St:   lazySt,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	return a, dir
}

// TestLazyServeTodayAndItemPagesRenderData verifies that in LazyLedgers mode
// where the published snapshot omits Items and Proposals, today() still reports
// the real priority proposal count and fact/practice/knowledge list and item
// pages still render their items.
func TestLazyServeTodayAndItemPagesRenderData(t *testing.T) {
	a, _ := buildLazyServePageApp(t)
	ctx := context.Background()

	// Sanity check: the published snapshot itself is slimmed.
	snap, done := a.read()
	done()
	if !snap.ProposalsSlimmed() || snap.Items != nil || snap.Graph != nil {
		t.Fatalf("expected slim lazy snapshot, got slim=%v items=%v graph=%v", snap.ProposalsSlimmed(), snap.Items != nil, snap.Graph != nil)
	}

	// today() overview card must show count 1 (matching pending high-risk proposal), not 0.
	card, err := a.today(ctx, &ext.UIRequest{})
	if err != nil {
		t.Fatalf("today(): %v", err)
	}
	rawCard, _ := json.Marshal(card)
	if !strings.Contains(string(rawCard), `"value":"1"`) {
		t.Fatalf("today() priority count is not 1 in lazy mode: %s", rawCard)
	}

	// fact, practice, and knowledge tabs must list their respective items.
	for tab, wantClaim := range map[string]string{
		"fact":      "Synthetic fact claim alpha",
		"practice":  "Synthetic practice claim beta",
		"knowledge": "Synthetic knowledge claim gamma",
	} {
		v := a.listPage(tr{en: true}, page{Tab: tab})
		raw, _ := json.Marshal(v)
		if !strings.Contains(string(raw), wantClaim) {
			t.Fatalf("tab %q missing %q in lazy mode: %s", tab, wantClaim, raw)
		}
	}

	// itemPage must also render the item in lazy mode.
	iv := a.itemPage(page{Tab: "fact", Open: "it-fact-1"})
	rawItem, _ := json.Marshal(iv)
	if !strings.Contains(string(rawItem), "Synthetic fact claim alpha") {
		t.Fatalf("itemPage missing item in lazy mode: %s", rawItem)
	}
}

// TestDegradedProposalReadNeverPassesSlimmedProposalsToReview verifies that
// when Store.mu is held past the timeout and the read-only disk fallback fails,
// slimmed proposals (Change == nil) are never passed to proposalDirection or
// batchConfirmSections (preventing a write profile from rendering as withdraw).
func TestDegradedProposalReadNeverPassesSlimmedProposalsToReview(t *testing.T) {
	a, dir := buildLazyServePageApp(t)

	// Re-publish while a proposal lease is held so the published snapshot carries
	// a slimmed person_card summary (Change == nil), then simulate lock contention
	// combined with a broken on-disk ledger/proposals.json fallback.
	a.c.St.Lock()
	rel, err := a.c.St.AcquireLedger(store.LedgerDomainProposals)
	if err != nil {
		a.c.St.Unlock()
		t.Fatal(err)
	}
	a.c.Publish()
	rel()
	// Keep Store.mu held to trigger readWithLedgersChecked timeout, and corrupt
	// proposals.json so LoadReadOnlyLedgers fails.
	defer a.c.St.Unlock()

	snap, done := a.read()
	done()
	if !snap.ProposalsSlimmed() || len(snap.Proposals) != 1 || len(snap.Proposals[0].Change) != 0 {
		t.Fatalf("expected slimmed person_card summary on snapshot, got %+v", snap.Proposals)
	}
	if err := os.WriteFile(filepath.Join(dir, store.LedgerProposalsFile), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	// readWithLedgersChecked must strip slimmed proposals when fallback fails.
	st, relRead, busy := a.readWithLedgersChecked(store.LedgerDomainProposals)
	defer relRead()
	if !busy || !st.ProposalsSlimmed() || len(st.Proposals) != 0 {
		t.Fatalf("degraded read leaked slimmed proposals: busy=%v slim=%v len=%d", busy, st.ProposalsSlimmed(), len(st.Proposals))
	}

	// reviewPage must never mislabel the write-profile person_card as "Withdraw profile".
	v := a.reviewPage(tr{en: true}, &page{Tab: tabReview}, 2)
	rawReview, _ := json.Marshal(v)
	if strings.Contains(string(rawReview), "Withdraw profile") {
		t.Fatalf("degraded reviewPage mislabeled write profile as withdraw: %s", rawReview)
	}

	// batchConfirmSections must refuse a slimmed state instead of running fingerprint checks.
	secs, shown := a.batchConfirmSections(tr{en: true}, snap, page{Tab: tabReview, Batch: reviewBatchConfirm})
	if len(secs) != 0 || len(shown) != 0 {
		t.Fatalf("batchConfirmSections accepted slimmed state: secs=%d shown=%d", len(secs), len(shown))
	}
}

// TestItemsSidecarReadOnlyPageNeverWritesOrLeaksTxn verifies on a real split
// store with an active items-v3.json sidecar that:
//  1. opening fact/practice/knowledge list and item pages does not rewrite
//     items-v3.json (identical content and mtime, zero item saves), and
//  2. while a daily transaction is active with uncommitted item mutations in
//     memory, read-only item pages only render committed disk items and never
//     create items-v3.json.txn.
func TestItemsSidecarReadOnlyPageNeverWritesOrLeaksTxn(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-12-25"}
	st.S.Items = map[string]*store.Item{
		"it-fact-1": {
			ID: "it-fact-1", Class: store.Fact, Claim: "Committed synthetic fact alpha",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
		"it-prac-1": {
			ID: "it-prac-1", Class: store.Practice, Claim: "Committed synthetic practice beta",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
		"it-know-1": {
			ID: "it-know-1", Class: store.Knowledge, Claim: "Committed synthetic knowledge gamma",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-12-25", false); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	lazySt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:       true,
		LazyLedgers:        true,
		LazyMemberSummary:  true,
		SlimServeEntries:   true,
		BuildGraphHotIndex: buildServeGraphHotIndex,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lazySt.Close() })
	if !lazySt.HasItemsSidecar() {
		t.Fatal("expected items-v3.json sidecar to exist after CompactState")
	}

	a := newApp()
	a.c = &curate.Curator{
		St:   lazySt,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	itemsPath := filepath.Join(dir, store.ItemsSidecarFile)
	txnItemsPath := filepath.Join(dir, store.ItemsSidecarFile+".txn")
	beforeBytes, err := os.ReadFile(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	savesBefore := lazySt.ItemsSaveCount()

	// Sleep briefly so any accidental rewrite would advance mtime even on coarse filesystems.
	time.Sleep(20 * time.Millisecond)

	// Open all three item tabs and the detail page.
	for tab, want := range map[string]string{
		"fact":      "Committed synthetic fact alpha",
		"practice":  "Committed synthetic practice beta",
		"knowledge": "Committed synthetic knowledge gamma",
	} {
		v := a.listPage(tr{en: true}, page{Tab: tab})
		raw, _ := json.Marshal(v)
		if !strings.Contains(string(raw), want) {
			t.Fatalf("tab %q missing %q: %s", tab, want, raw)
		}
	}
	iv := a.itemPage(page{Tab: "fact", Open: "it-fact-1"})
	if raw, _ := json.Marshal(iv); !strings.Contains(string(raw), "Committed synthetic fact alpha") {
		t.Fatalf("itemPage missing committed item: %s", raw)
	}

	afterBytes, err := os.ReadFile(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("items-v3.json content changed when opening read-only pages")
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("items-v3.json mtime changed on read-only pages: %v -> %v", beforeInfo.ModTime(), afterInfo.ModTime())
	}
	if lazySt.ItemsSaveCount() != savesBefore {
		t.Fatalf("ItemsSaveCount increased on read-only pages: %d -> %d", savesBefore, lazySt.ItemsSaveCount())
	}

	// Start an active daily transaction with uncommitted in-memory item edits and
	// verify read-only pages still serve only committed items and never create items-v3.json.txn.
	lazySt.Lock()
	lazySt.BeginTxn()
	lazySt.S.Items = map[string]*store.Item{
		"it-fact-1": {
			ID: "it-fact-1", Class: store.Fact, Claim: "UNCOMMITTED OVERWRITE FACT",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 3,
		},
		"it-fact-uncommitted": {
			ID: "it-fact-uncommitted", Class: store.Fact, Claim: "UNCOMMITTED NEW FACT",
			Status: "confirmed", FirstSeen: "2026-12-25", LastSeen: "2026-12-25", Sources: 1,
		},
	}

	// Run read-only pages from a separate goroutine while Store.mu is held by the active txn.
	done := make(chan struct{})
	var listRaw, itemRaw []byte
	go func() {
		defer close(done)
		lv := a.listPage(tr{en: true}, page{Tab: "fact"})
		listRaw, _ = json.Marshal(lv)
		dv := a.itemPage(page{Tab: "fact", Open: "it-fact-1"})
		itemRaw, _ = json.Marshal(dv)
	}()
	<-done

	lazySt.AbortTxn()
	lazySt.Unlock()

	if !strings.Contains(string(listRaw), "Committed synthetic fact alpha") {
		t.Fatalf("listPage during txn missing committed item: %s", listRaw)
	}
	if strings.Contains(string(listRaw), "UNCOMMITTED") {
		t.Fatalf("listPage leaked uncommitted txn item: %s", listRaw)
	}
	if !strings.Contains(string(itemRaw), "Committed synthetic fact alpha") || strings.Contains(string(itemRaw), "UNCOMMITTED") {
		t.Fatalf("itemPage during txn leaked or lost item: %s", itemRaw)
	}
	if _, err := os.Stat(txnItemsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only page created items-v3.json.txn during active txn: err=%v", err)
	}
	finalInfo, err := os.Stat(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !finalInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("items-v3.json mtime changed during txn page reads: %v -> %v", beforeInfo.ModTime(), finalInfo.ModTime())
	}
}

// TestItemsSidecarCorruptShowsLoadErrorNotEmpty verifies that when items-v3.json
// is corrupt, fact/practice/knowledge list pages and item detail pages show a
// load failure message rather than rendering an empty list or missing-item view.
func TestItemsSidecarCorruptShowsLoadErrorNotEmpty(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-12-25"}
	st.S.Items = map[string]*store.Item{
		"it-fact-1": {
			ID: "it-fact-1", Class: store.Fact, Claim: "Committed synthetic fact alpha",
			Status: "confirmed", FirstSeen: "2026-12-20", LastSeen: "2026-12-25", Sources: 2,
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-12-25", false); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	lazySt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:       true,
		LazyLedgers:        true,
		LazyMemberSummary:  true,
		SlimServeEntries:   true,
		BuildGraphHotIndex: buildServeGraphHotIndex,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lazySt.Close() })

	a := newApp()
	a.c = &curate.Curator{
		St:   lazySt,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	// Corrupt items-v3.json in place.
	if err := os.WriteFile(filepath.Join(dir, store.ItemsSidecarFile), []byte("{corrupt items json"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tab := range []string{"fact", "practice", "knowledge"} {
		v := a.listPage(tr{en: true}, page{Tab: tab})
		raw, _ := json.Marshal(v)
		s := string(raw)
		if !strings.Contains(s, "Failed to load items") {
			t.Fatalf("tab %q missing load failure message on corrupt items-v3.json: %s", tab, s)
		}
		if strings.Contains(s, "Nothing here yet") || strings.Contains(s, `"type":"empty"`) {
			t.Fatalf("tab %q rendered empty list instead of load failure: %s", tab, s)
		}
	}

	iv := a.itemPage(page{Tab: "fact", Open: "it-fact-1"})
	rawItem, _ := json.Marshal(iv)
	if !strings.Contains(string(rawItem), "Failed to load items") {
		t.Fatalf("itemPage missing load failure message on corrupt items-v3.json: %s", rawItem)
	}
	if strings.Contains(string(rawItem), `"type":"empty"`) {
		t.Fatalf("itemPage rendered empty view instead of load failure: %s", rawItem)
	}
}
