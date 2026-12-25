package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func seedSyntheticReactionChat(tb testing.TB, msgCount int) (dir string, e *Engine, src *bytesDownloadSource, sc SourceChat, chatID string, dayStr string, baseAt time.Time) {
	tb.Helper()
	dir = tb.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		tb.Fatalf("NewStore: %v", err)
	}
	tz := time.UTC
	st.zone = tz
	e = &Engine{
		Store:     st,
		Selection: func() *Selection { sel := Defaults(); return &sel },
	}
	sc = SourceChat{ID: "perf-group-1", Name: "Engineering Updates", Kind: "group"}
	chatID = ChatID("chat", sc.ID)
	src = &bytesDownloadSource{named: "chat"}

	nowDay := time.Now().In(tz)
	baseAt = time.Date(nowDay.Year(), nowDay.Month(), nowDay.Day(), 8, 0, 0, 0, tz)
	dayStr = baseAt.Format("2006-01-02")

	msgs := make([]SourceMessage, 0, msgCount)
	for i := range msgCount {
		at := baseAt.Add(time.Duration(i) * 5 * time.Second)
		text := fmt.Sprintf("Synthetic status message %04d covering build telemetry and rollout notes", i)
		if i == 101 {
			text += "\n[Reactions] Me: OK"
		}
		msgs = append(msgs, SourceMessage{
			ID:         fmt.Sprintf("m-%04d", i),
			SenderID:   "u-alice",
			SenderName: "Alice",
			Mine:       i%2 == 0,
			Type:       "TEXT",
			Text:       text,
			At:         at,
		})
	}
	n, err := e.Ingest(context.Background(), src, sc, msgs)
	if err != nil || n != msgCount {
		tb.Fatalf("seed ingest: n=%d err=%v", n, err)
	}
	// Close and reopen so baselines (.receipts.json and retention.json) are settled and caches start cold.
	if err := st.CloseArchive(); err != nil {
		tb.Fatalf("CloseArchive: %v", err)
	}
	st2, err := NewStore(dir)
	if err != nil {
		tb.Fatalf("reopen NewStore: %v", err)
	}
	st2.zone = tz
	e = &Engine{
		Store:     st2,
		Selection: func() *Selection { sel := Defaults(); return &sel },
	}
	return dir, e, src, sc, chatID, dayStr, baseAt
}

func TestUpdateMessageReactionsV2DeltasAndLazyLedger(t *testing.T) {
	_, e, src, sc, chatID, dayStr, baseAt := seedSyntheticReactionChat(t, 200)
	ctx := context.Background()

	receiptPath := e.Store.path(KindChat, chatID, ingestReceipts)
	receiptLogPath := e.Store.path(KindChat, chatID, ingestReceiptLog)
	ledgerPath := e.Store.ledgerPath(chatID)
	ledgerLogPath := e.Store.path(KindChat, chatID, retentionLog)
	journalPath := e.Store.path(KindChat, chatID, ingestJournal)

	origReceiptBase, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("read receipt baseline: %v", err)
	}
	origLedgerBase, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read ledger baseline: %v", err)
	}

	var capturedIntents []ingestIntent
	e.Store.ingestWrite = func(path string, data []byte) error {
		if path == journalPath {
			var in ingestIntent
			if err := json.Unmarshal(data, &in); err != nil {
				return err
			}
			capturedIntents = append(capturedIntents, in)
		}
		return archiveWrite(path, data)
	}

	targetAt := baseAt.Add(100 * 5 * time.Second)
	updateMsg := SourceMessage{
		ID:               "m-0100",
		Mine:             true,
		At:               targetAt,
		Text:             "Synthetic status message 0100\n[Reactions] Alice: THUMBSUP(Like)",
		Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
		ReactionsUpdated: true,
	}

	// 1. First real reaction update must emit a Version 2 delta intent and never rewrite baselines.
	if n, err := e.Ingest(ctx, src, sc, []SourceMessage{updateMsg}); err != nil || n != 0 {
		t.Fatalf("first reaction update: n=%d err=%v", n, err)
	}
	if len(capturedIntents) != 1 {
		t.Fatalf("captured %d intents, want 1", len(capturedIntents))
	}
	in := capturedIntents[0]
	if in.Version != 2 || in.Receipts != nil || len(in.Retention) != 0 || in.ReceiptDelta == nil || in.RetentionDelta == nil {
		t.Fatalf("expected Version 2 delta intent without full baselines, got version=%d receipts=%v retentionBytes=%d receiptDelta=%v retentionDelta=%v",
			in.Version, in.Receipts != nil, len(in.Retention), in.ReceiptDelta != nil, in.RetentionDelta != nil)
	}
	if got, err := os.ReadFile(receiptPath); err != nil || !bytes.Equal(got, origReceiptBase) {
		t.Fatalf("receipt baseline was rewritten on small reaction update (err=%v)", err)
	}
	if got, err := os.ReadFile(ledgerPath); err != nil || !bytes.Equal(got, origLedgerBase) {
		t.Fatalf("ledger baseline was rewritten on small reaction update (err=%v)", err)
	}
	if st, err := os.Stat(receiptLogPath); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty receipt delta log: err=%v", err)
	}
	if st, err := os.Stat(ledgerLogPath); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty retention delta log: err=%v", err)
	}

	// Warm one read after the first delta append so overlay cache reflects the delta log.
	if n, err := e.Ingest(ctx, src, sc, []SourceMessage{updateMsg}); err != nil || n != 0 {
		t.Fatalf("warm idempotent replay: n=%d err=%v", n, err)
	}

	// 2. Idempotent replays must cause zero intents, zero baseline reads, and zero log reads.
	rBase0 := e.Store.receiptsCache.baseReads.Load()
	rLog0 := e.Store.receiptsCache.logReads.Load()
	lBase0 := e.Store.ledgerCache.baseReads.Load()
	lLog0 := e.Store.ledgerCache.logReads.Load()
	intentsBefore := len(capturedIntents)

	for range 20 {
		if n, err := e.Ingest(ctx, src, sc, []SourceMessage{updateMsg}); err != nil || n != 0 {
			t.Fatalf("idempotent replay: n=%d err=%v", n, err)
		}
	}
	if len(capturedIntents) != intentsBefore {
		t.Fatalf("idempotent replay wrote %d intents, want 0", len(capturedIntents)-intentsBefore)
	}
	if got := e.Store.receiptsCache.baseReads.Load() - rBase0; got != 0 {
		t.Fatalf("idempotent replay performed %d receipt baseline reads, want 0", got)
	}
	if got := e.Store.receiptsCache.logReads.Load() - rLog0; got != 0 {
		t.Fatalf("idempotent replay performed %d receipt log reads, want 0", got)
	}
	if got := e.Store.ledgerCache.baseReads.Load() - lBase0; got != 0 {
		t.Fatalf("idempotent replay performed %d ledger baseline reads, want 0", got)
	}
	if got := e.Store.ledgerCache.logReads.Load() - lLog0; got != 0 {
		t.Fatalf("idempotent replay performed %d ledger log reads, want 0", got)
	}

	// 3. Subsequent distinct reaction updates must reuse cached baselines (0 additional baseline reads/rewrites).
	for _, key := range []string{"OK", "CLAP", "HEART", "SMILE", ""} {
		m := SourceMessage{
			ID:               "m-0100",
			Mine:             true,
			At:               targetAt,
			ReactionsUpdated: true,
		}
		if key != "" {
			m.Text = "Synthetic status message 0100\n[Reactions] Alice: " + key
			m.Reactions = []history.SourceReaction{{Key: key, Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}}
		}
		if n, err := e.Ingest(ctx, src, sc, []SourceMessage{m}); err != nil || n != 0 {
			t.Fatalf("update reaction %q: n=%d err=%v", key, n, err)
		}
	}
	if got := e.Store.receiptsCache.baseReads.Load() - rBase0; got != 0 {
		t.Fatalf("subsequent delta updates performed %d receipt baseline reads, want 0", got)
	}
	if got := e.Store.ledgerCache.baseReads.Load() - lBase0; got != 0 {
		t.Fatalf("subsequent delta updates performed %d ledger baseline reads, want 0", got)
	}
	if got, err := os.ReadFile(receiptPath); err != nil || !bytes.Equal(got, origReceiptBase) {
		t.Fatalf("receipt baseline was rewritten after delta updates (err=%v)", err)
	}
	if got, err := os.ReadFile(ledgerPath); err != nil || !bytes.Equal(got, origLedgerBase) {
		t.Fatalf("ledger baseline was rewritten after delta updates (err=%v)", err)
	}

	// Verify final on-disk day/receipt/ledger consistency.
	_, _, _, ident, err := e.DayWithIdentity(chatID, dayStr)
	if err != nil {
		t.Fatalf("DayWithIdentity: %v", err)
	}
	foundTarget := false
	for _, mi := range ident.Messages {
		if mi.Ref == "m-0100" && !mi.Ambiguous {
			foundTarget = true
		}
	}
	if !foundTarget {
		t.Fatalf("m-0100 identity lost after delta updates")
	}

	// 4. Refs-only update (block already has "[Reactions] Me: OK", only ReactionRefs changes) must not read ledger or append logs.
	receiptLogBefore, _ := archiveLogSize(receiptLogPath)
	ledgerLogBefore, _ := archiveLogSize(ledgerLogPath)
	lBaseBeforeRefs := e.Store.ledgerCache.baseReads.Load()
	lLogBeforeRefs := e.Store.ledgerCache.logReads.Load()

	refsOnlyMsg := SourceMessage{
		ID:               "m-0101",
		Mine:             false,
		At:               baseAt.Add(101 * 5 * time.Second),
		Text:             "Synthetic status message 0101\n[Reactions] Me: OK",
		Reactions:        []history.SourceReaction{{Key: "OK", Mine: true, Count: 1, Operators: []history.ReactionOperator{{UserID: "me", UserName: "Me"}}}},
		ReactionsUpdated: true,
	}
	if n, err := e.Ingest(ctx, src, sc, []SourceMessage{refsOnlyMsg}); err != nil || n != 0 {
		t.Fatalf("refs-only update: n=%d err=%v", n, err)
	}
	c, ok := e.Store.Chat(chatID)
	if !ok || len(c.ReactionRefs) != 1 || c.ReactionRefs[0].MessageID != "m-0101" {
		t.Fatalf("expected ReactionRefs to record m-0101, got %+v", c.ReactionRefs)
	}
	if got := e.Store.ledgerCache.baseReads.Load() - lBaseBeforeRefs; got != 0 {
		t.Fatalf("refs-only update read ledger baseline %d times, want 0", got)
	}
	if got := e.Store.ledgerCache.logReads.Load() - lLogBeforeRefs; got != 0 {
		t.Fatalf("refs-only update read ledger log %d times, want 0", got)
	}
	if after, _ := archiveLogSize(receiptLogPath); after != receiptLogBefore {
		t.Fatalf("refs-only update grew receipt delta log from %d to %d", receiptLogBefore, after)
	}
	if after, _ := archiveLogSize(ledgerLogPath); after != ledgerLogBefore {
		t.Fatalf("refs-only update grew retention delta log from %d to %d", ledgerLogBefore, after)
	}
}

func TestUpdateMessageReactionsV2CrashRecovery(t *testing.T) {
	cases := []struct {
		name   string
		inject func(st *Store, chatID string, failErr error)
	}{
		{
			name: "fail_before_retention_log_append",
			inject: func(st *Store, chatID string, failErr error) {
				target := st.path(KindChat, chatID, retentionLog)
				st.ingestAppend = func(path string, raw []byte) error {
					if path == target {
						return failErr
					}
					return appendArchiveDelta(path, raw)
				}
			},
		},
		{
			name: "torn_tail_in_receipt_log_append",
			inject: func(st *Store, chatID string, failErr error) {
				target := st.path(KindChat, chatID, ingestReceiptLog)
				st.ingestAppend = func(path string, raw []byte) error {
					if path == target {
						// Write an unterminated partial JSON line to simulate power loss mid-append.
						f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
						if err != nil {
							return err
						}
						_, _ = f.Write(raw[:len(raw)/2])
						_ = f.Close()
						return failErr
					}
					return appendArchiveDelta(path, raw)
				}
			},
		},
		{
			name: "fail_before_meta_write",
			inject: func(st *Store, chatID string, failErr error) {
				target := st.path(KindChat, chatID, "meta.json")
				st.ingestWrite = func(path string, data []byte) error {
					if path == target {
						return failErr
					}
					return archiveWrite(path, data)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, e, src, sc, chatID, dayStr, baseAt := seedSyntheticReactionChat(t, 40)
			failErr := errors.New("injected crash")
			tc.inject(e.Store, chatID, failErr)

			targetAt := baseAt.Add(10 * 5 * time.Second)
			rxMsg := SourceMessage{
				ID:               "m-0010",
				Mine:             true,
				At:               targetAt,
				Text:             "Synthetic status message 0010\n[Reactions] Alice: THUMBSUP(Like)",
				Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Label: "Like", Mine: true, Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
				ReactionsUpdated: true,
			}
			_, err := e.Ingest(context.Background(), src, sc, []SourceMessage{rxMsg})
			if !errors.Is(err, failErr) {
				t.Fatalf("expected injected crash error, got %v", err)
			}

			// Reopen with a clean Store and settle the unfinished V2 intent.
			reopened, err := NewStore(dir)
			if err != nil {
				t.Fatalf("reopen NewStore: %v", err)
			}
			reopened.zone = time.UTC
			if err := reopened.SettleIngest(src.Name(), sc.ID); err != nil {
				t.Fatalf("SettleIngest: %v", err)
			}

			// Journal must be gone after recovery.
			if _, err := os.Stat(reopened.path(KindChat, chatID, ingestJournal)); !os.IsNotExist(err) {
				t.Fatalf("journal still exists after recovery: err=%v", err)
			}

			// Day file, DayWithIdentity, receipts, ledger, and ReactionRefs must all reflect the recovered update.
			rawDay, err := os.ReadFile(reopened.path(KindChat, chatID, "messages", dayStr+".md"))
			if err != nil {
				t.Fatalf("read recovered day file: %v", err)
			}
			if !strings.Contains(string(rawDay), "  [Reactions] Alice: THUMBSUP(Like)\n") {
				t.Fatalf("recovered day file missing updated reaction:\n%s", string(rawDay))
			}

			reopenedEngine := &Engine{Store: reopened}
			_, _, _, ident, err := reopenedEngine.DayWithIdentity(chatID, dayStr)
			if err != nil {
				t.Fatalf("DayWithIdentity after recovery: %v", err)
			}
			found := false
			for _, mi := range ident.Messages {
				if mi.Ref == "m-0010" && !mi.Ambiguous {
					found = true
				}
			}
			if !found {
				t.Fatalf("m-0010 identity missing after recovery")
			}

			ledger, ok, err := reopened.readLedger(chatID)
			if err != nil || !ok {
				t.Fatalf("readLedger after recovery: ok=%v err=%v", ok, err)
			}
			_, _, dlines := dayLines(string(rawDay))
			ledgerMatched := false
			for _, dl := range dlines {
				if strings.Contains(dl.text, "[Reactions] Alice: THUMBSUP(Like)") {
					if _, has := ledger.Lines[dayStr][dl.key]; has {
						ledgerMatched = true
					}
				}
			}
			if !ledgerMatched {
				t.Fatalf("retention ledger missing recovered reaction line key")
			}

			c, ok := reopened.Chat(chatID)
			if !ok || len(c.ReactionRefs) != 1 || c.ReactionRefs[0].MessageID != "m-0010" {
				t.Fatalf("ReactionRefs not recovered: ok=%v refs=%+v", ok, c.ReactionRefs)
			}
		})
	}
}

func TestArchiveCachesBoundedAndExternalInvalidation(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	st.receiptsCache.maxBytes.Store(4096)
	st.ledgerCache.maxBytes.Store(4096)

	now := time.Now().UTC().Truncate(time.Second)
	for i := range 80 {
		id := fmt.Sprintf("chat-bounded-%03d", i)
		if err := os.MkdirAll(st.path(KindChat, id), 0o700); err != nil {
			t.Fatal(err)
		}
		r := messageReceipts{
			Source: "chat",
			Chat:   fmt.Sprintf("bounded-%03d", i),
			IDs:    map[string]time.Time{"m1": now},
			Lines:  map[string]messageReceiptLine{"m1": {Hash: "h1"}},
		}
		if err := writeJSON(st.path(KindChat, id, ingestReceipts), r); err != nil {
			t.Fatal(err)
		}
		l := retentionLedger{
			Version: 1,
			Rule:    RuleGroup,
			Lines:   map[string]map[string]string{"2026-12-25": {"k1": RuleDM}},
		}
		if err := writeJSON(st.ledgerPath(id), l); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := st.readReceiptView(id); err != nil || !ok {
			t.Fatalf("readReceiptView(%s): ok=%v err=%v", id, ok, err)
		}
		if _, ok, err := st.readLedgerView(id); err != nil || !ok {
			t.Fatalf("readLedgerView(%s): ok=%v err=%v", id, ok, err)
		}
	}

	st.receiptsCache.mu.Lock()
	rEntries, rBytes := len(st.receiptsCache.entries), st.receiptsCache.bytes
	st.receiptsCache.mu.Unlock()
	if rEntries > receiptCacheMaxEntries || rBytes > 4096 {
		t.Fatalf("receiptCache exceeded bounds: entries=%d (max %d) bytes=%d (max 4096)", rEntries, receiptCacheMaxEntries, rBytes)
	}

	st.ledgerCache.mu.Lock()
	lEntries, lBytes := len(st.ledgerCache.entries), st.ledgerCache.bytes
	st.ledgerCache.mu.Unlock()
	if lEntries > ledgerCacheMaxEntries || lBytes > 4096 {
		t.Fatalf("ledgerCache exceeded bounds: entries=%d (max %d) bytes=%d (max 4096)", lEntries, ledgerCacheMaxEntries, lBytes)
	}

	// Verify external on-disk baseline modification invalidates both caches via file stamp.
	targetID := "chat-bounded-079"
	updatedReceipts := messageReceipts{
		Source: "chat",
		Chat:   "bounded-079",
		Gen:    2,
		IDs:    map[string]time.Time{"m1": now, "m2": now.Add(time.Minute)},
		Lines:  map[string]messageReceiptLine{"m1": {Hash: "h1"}, "m2": {Hash: "h2"}},
	}
	if err := writeJSON(st.path(KindChat, targetID, ingestReceipts), updatedReceipts); err != nil {
		t.Fatal(err)
	}
	rv, ok, err := st.readReceiptView(targetID)
	if err != nil || !ok {
		t.Fatalf("readReceiptView after external write: ok=%v err=%v", ok, err)
	}
	if _, hasM2 := rv.lookupID("m2"); !hasM2 || rv.gen != 2 {
		t.Fatalf("receiptCache returned stale data after external write: gen=%d hasM2=%v", rv.gen, hasM2)
	}

	updatedLedger := retentionLedger{
		Version: 1,
		Gen:     2,
		Rule:    RuleGroup,
		Lines:   map[string]map[string]string{"2026-12-25": {"k1": RuleDM, "k2": RuleMentions}},
	}
	if err := writeJSON(st.ledgerPath(targetID), updatedLedger); err != nil {
		t.Fatal(err)
	}
	lv, ok, err := st.readLedgerView(targetID)
	if err != nil || !ok {
		t.Fatalf("readLedgerView after external write: ok=%v err=%v", ok, err)
	}
	if rule, hasK2 := lv.lookup("2026-12-25", "k2"); !hasK2 || rule != RuleMentions || lv.gen != 2 {
		t.Fatalf("ledgerCache returned stale data after external write: gen=%d hasK2=%v rule=%q", lv.gen, hasK2, rule)
	}
}

func BenchmarkUpdateMessageReactionsIdempotent(b *testing.B) {
	_, e, src, sc, _, _, baseAt := seedSyntheticReactionChat(b, 2000)
	ctx := context.Background()
	targetAt := baseAt.Add(1000 * 5 * time.Second)
	msg := SourceMessage{
		ID:               "m-1000",
		Mine:             true,
		At:               targetAt,
		Text:             "Synthetic status message 1000\n[Reactions] Alice: THUMBSUP(Like)",
		Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
		ReactionsUpdated: true,
	}
	// Apply once and warm cache so the benchmark measures steady-state idempotent polling.
	if _, err := e.Ingest(ctx, src, sc, []SourceMessage{msg}); err != nil {
		b.Fatalf("seed reaction: %v", err)
	}
	if _, err := e.Ingest(ctx, src, sc, []SourceMessage{msg}); err != nil {
		b.Fatalf("warm replay: %v", err)
	}

	rBase0 := e.Store.receiptsCache.baseReads.Load()
	lBase0 := e.Store.ledgerCache.baseReads.Load()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := e.Ingest(ctx, src, sc, []SourceMessage{msg}); err != nil {
			b.Fatalf("Ingest: %v", err)
		}
	}
	b.StopTimer()
	baseReads := (e.Store.receiptsCache.baseReads.Load() - rBase0) + (e.Store.ledgerCache.baseReads.Load() - lBase0)
	b.ReportMetric(float64(baseReads)/float64(max(b.N, 1)), "base_reads/op")
	if baseReads != 0 {
		b.Fatalf("expected 0 baseline JSON reads on idempotent replay, got %d", baseReads)
	}
}

func BenchmarkUpdateMessageReactionsDelta(b *testing.B) {
	_, e, src, sc, chatID, _, baseAt := seedSyntheticReactionChat(b, 2000)
	ctx := context.Background()
	targetAt := baseAt.Add(1000 * 5 * time.Second)
	msgs := [2]SourceMessage{
		{
			ID:               "m-1000",
			Mine:             true,
			At:               targetAt,
			Text:             "Synthetic status message 1000\n[Reactions] Alice: THUMBSUP(Like)",
			Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
			ReactionsUpdated: true,
		},
		{
			ID:               "m-1000",
			Mine:             true,
			At:               targetAt,
			Text:             "Synthetic status message 1000\n[Reactions] Alice: OK",
			Reactions:        []history.SourceReaction{{Key: "OK", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
			ReactionsUpdated: true,
		},
	}
	// Warm baseline caches with one real update.
	if _, err := e.Ingest(ctx, src, sc, []SourceMessage{msgs[0]}); err != nil {
		b.Fatalf("warm update: %v", err)
	}

	receiptPath := e.Store.path(KindChat, chatID, ingestReceipts)
	ledgerPath := e.Store.ledgerPath(chatID)
	var baseRewrites int64
	e.Store.ingestWrite = func(path string, data []byte) error {
		if path == receiptPath || path == ledgerPath {
			baseRewrites++
		}
		return archiveWrite(path, data)
	}

	rBase0 := e.Store.receiptsCache.baseReads.Load()
	lBase0 := e.Store.ledgerCache.baseReads.Load()
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		if _, err := e.Ingest(ctx, src, sc, []SourceMessage{msgs[(i+1)%2]}); err != nil {
			b.Fatalf("Ingest: %v", err)
		}
	}
	b.StopTimer()
	baseReads := (e.Store.receiptsCache.baseReads.Load() - rBase0) + (e.Store.ledgerCache.baseReads.Load() - lBase0)
	b.ReportMetric(float64(baseReads)/float64(max(b.N, 1)), "base_reads/op")
	b.ReportMetric(float64(baseRewrites)/float64(max(b.N, 1)), "base_rewrites/op")
}
