package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func kbTestCache(tag, fullAt, fetchedAt string) *KBProjectsCache {
	return &KBProjectsCache{
		FullReconciledAt: fullAt,
		Entries: []KBProjectCacheEntry{
			{
				ID:            "proj-1",
				Name:          "Synthetic " + tag,
				Aliases:       []string{"syn-" + tag},
				Dirs:          []string{"/work/" + tag},
				ListUpdatedAt: "2026-12-25T01:00:00Z",
				FetchedAt:     fetchedAt,
			},
		},
	}
}

func kbLedgerPath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, LedgerKBProjectsFile)
}

func buildSplitStoreWithProjects(t *testing.T, projects []entry.KBProject) string {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.Lock()
	st.S.Exits.Projects = projects
	if err := st.Save(); err != nil {
		st.Unlock()
		_ = st.Close()
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		_ = st.Close()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return dir
}

// TestKBProjectsTimestampOnlyShortCircuitAndSavePreservesProjects verifies that:
// 1) changing only refresh timestamps (FullReconciledAt / FetchedAt) does not rewrite disk,
// 2) changing real business fields writes immediately and honors txnActive,
// 3) a subsequent Store.Save() preserves the authoritative Projects list on disk and across reopen.
func TestKBProjectsTimestampOnlyShortCircuitAndSavePreservesProjects(t *testing.T) {
	wantProjects := []entry.KBProject{
		{ID: "proj-1", Name: "Synthetic Alpha"},
		{ID: "proj-2", Name: "Synthetic Beta"},
	}
	dir := buildSplitStoreWithProjects(t, wantProjects)
	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cache1 := kbTestCache("first", "2026-12-25T01:00:00.000000001Z", "2026-12-25T01:00:01.000000001Z")
	changed, err := st.UpdateKBProjectsFile(nil, cache1)
	if err != nil || !changed {
		t.Fatalf("first update changed=%v err=%v", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after first update = %d, want 1", got)
	}
	info1, err := os.Stat(kbLedgerPath(t, dir))
	if err != nil {
		t.Fatal(err)
	}

	// Only FullReconciledAt and FetchedAt change: must short-circuit with zero writes.
	cache2 := kbTestCache("first", "2026-12-25T02:00:00.999999999Z", "2026-12-25T02:00:01.999999999Z")
	changed, err = st.UpdateKBProjectsFile(nil, cache2)
	if err != nil || changed {
		t.Fatalf("timestamp-only update changed=%v err=%v, want false, nil", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after timestamp-only update = %d, want 1", got)
	}
	info2, err := os.Stat(kbLedgerPath(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !info2.ModTime().Equal(info1.ModTime()) {
		t.Fatal("ledger rewritten despite timestamp-only change")
	}
	loaded, err := LoadKBProjectsFile(dir)
	if err != nil || loaded.Cache == nil || loaded.Cache.FullReconciledAt != cache1.FullReconciledAt {
		t.Fatalf("on-disk timestamp drifted: %+v err=%v", loaded, err)
	}
	if len(loaded.Projects) != 2 || loaded.Projects[0].ID != "proj-1" || loaded.Projects[1].ID != "proj-2" {
		t.Fatalf("authoritative projects altered on cache update: %+v", loaded.Projects)
	}

	// Changing a real business field writes immediately outside a transaction.
	cache3 := kbTestCache("renamed", "2026-12-25T03:00:00Z", "2026-12-25T03:00:01Z")
	changed, err = st.UpdateKBProjectsFile(nil, cache3)
	if err != nil || !changed {
		t.Fatalf("business change update changed=%v err=%v", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 2 {
		t.Fatalf("writes after business change = %d, want 2", got)
	}

	// Active transaction must reject out-of-band cache writes with ErrTxnActive.
	st.Lock()
	st.BeginTxn()
	st.Unlock()
	if _, err := st.UpdateKBProjectsFile(nil, kbTestCache("during-txn", "2026-12-25T04:00:00Z", "2026-12-25T04:00:01Z")); !errors.Is(err, ErrTxnActive) {
		t.Fatalf("update during txn err=%v, want ErrTxnActive", err)
	}
	if got := st.KBProjectsWriteCount(); got != 2 {
		t.Fatalf("txnActive write leaked to disk: writes=%d", got)
	}
	st.Lock()
	st.AbortTxn()
	st.Unlock()

	// After a full Store.Save(), the authoritative Projects list and updated cache both remain intact.
	st.Lock()
	st.PutNewEntry(&entry.Entry{
		ID: "synth-kb-save-1", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic entry triggering save",
		First: "2026-12-25", Last: "2026-12-25", Count: 1,
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Store.Save(): %v", err)
	}
	st.Unlock()

	loadedAfterSave, err := LoadKBProjectsFile(dir)
	if err != nil {
		t.Fatalf("LoadKBProjectsFile after Save: %v", err)
	}
	if len(loadedAfterSave.Projects) != 2 || loadedAfterSave.Projects[0].Name != "Synthetic Alpha" || loadedAfterSave.Projects[1].Name != "Synthetic Beta" {
		t.Fatalf("projects lost after Store.Save(): %+v", loadedAfterSave.Projects)
	}
	if loadedAfterSave.Cache == nil || len(loadedAfterSave.Cache.Entries) != 1 || loadedAfterSave.Cache.Entries[0].Name != "Synthetic renamed" {
		t.Fatalf("cache lost after Store.Save(): %+v", loadedAfterSave.Cache)
	}

	// Reopening the split store confirms the authoritative projects survive restart.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("reopen after Save: %v", err)
	}
	defer reopened.Close()
	if len(reopened.S.Exits.Projects) != 2 || reopened.S.Exits.Projects[1].Name != "Synthetic Beta" {
		t.Fatalf("reopened projects mismatch: %+v", reopened.S.Exits.Projects)
	}
}

// TestSplitStoreKBProjectsMissingCorruptTruncatedNoExtraOverwrite verifies on a
// real split store that missing, corrupt, or truncated ledger/kb-projects.json
// fails startup and LoadKBProjectsFile (for corrupt/truncated) just like main,
// without degrading to an empty list or overwriting the on-disk file.
func TestSplitStoreKBProjectsMissingCorruptTruncatedNoExtraOverwrite(t *testing.T) {
	projects := []entry.KBProject{
		{ID: "proj-1", Name: "Synthetic Alpha"},
		{ID: "proj-2", Name: "Synthetic Beta"},
	}

	cases := []struct {
		name          string
		mutate        func(t *testing.T, path string)
		wantLoadError bool
		expectExists  bool
	}{
		{
			name: "missing",
			mutate: func(t *testing.T, path string) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			},
			wantLoadError: false, // LoadKBProjectsFile treats missing as empty, matching main.
			expectExists:  false,
		},
		{
			name: "corrupt",
			mutate: func(t *testing.T, path string) {
				if err := os.WriteFile(path, []byte("not valid json !!!"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantLoadError: true,
			expectExists:  true,
		},
		{
			name: "truncated",
			mutate: func(t *testing.T, path string) {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw[:len(raw)/2], 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantLoadError: true,
			expectExists:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := buildSplitStoreWithProjects(t, projects)
			path := kbLedgerPath(t, dir)
			tc.mutate(t, path)

			var beforeBytes []byte
			if tc.expectExists {
				var err error
				beforeBytes, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}

			// Startup must fail rather than degrading to empty and risking overwriting projects.
			st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
			if err == nil {
				_ = st.Close()
				t.Fatalf("OpenWithOptions succeeded on %s ledger/kb-projects.json, want error", tc.name)
			}

			// LoadKBProjectsFile must match main: error on corrupt/truncated, never swallow parse failure.
			_, loadErr := LoadKBProjectsFile(dir)
			if tc.wantLoadError && loadErr == nil {
				t.Fatalf("LoadKBProjectsFile swallowed error on %s file", tc.name)
			}
			if !tc.wantLoadError && loadErr != nil {
				t.Fatalf("LoadKBProjectsFile unexpected error on %s file: %v", tc.name, loadErr)
			}

			// On-disk file must be completely untouched (never overwritten with empty projects).
			afterBytes, statErr := os.ReadFile(path)
			if tc.expectExists {
				if statErr != nil {
					t.Fatalf("file disappeared after failed open: %v", statErr)
				}
				if !bytes.Equal(beforeBytes, afterBytes) {
					t.Fatalf("file was modified on %s startup: before=%q after=%q", tc.name, beforeBytes, afterBytes)
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("missing file was created on failed open: err=%v content=%q", statErr, afterBytes)
			}
		})
	}
}

// TestSplitStoreKBProjectsRuntimeMissingCorruptTruncated verifies runtime
// UpdateKBProjectsFile behavior on a real lazy split store when
// ledger/kb-projects.json goes missing, becomes corrupt, or is truncated.
func TestSplitStoreKBProjectsRuntimeMissingCorruptTruncated(t *testing.T) {
	wantProjects := []entry.KBProject{
		{ID: "proj-1", Name: "Synthetic Alpha", Aliases: []string{"alpha"}, Dirs: []string{"/work/alpha"}},
		{ID: "proj-2", Name: "Synthetic Beta", Aliases: []string{"beta"}, Dirs: []string{"/work/beta"}},
	}
	cache := kbTestCache("runtime", "2026-12-25T05:00:00Z", "2026-12-25T05:00:01Z")

	t.Run("missing_restores_in_memory_projects", func(t *testing.T) {
		dir := buildSplitStoreWithProjects(t, wantProjects)
		st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		path := kbLedgerPath(t, dir)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}

		changed, err := st.UpdateKBProjectsFile(nil, cache)
		if err != nil || !changed {
			t.Fatalf("UpdateKBProjectsFile on missing file: changed=%v err=%v, want true, nil", changed, err)
		}
		if got := st.KBProjectsWriteCount(); got != 1 {
			t.Fatalf("KBProjectsWriteCount = %d, want 1", got)
		}

		loaded, err := LoadKBProjectsFile(dir)
		if err != nil {
			t.Fatalf("LoadKBProjectsFile after missing recovery: %v", err)
		}
		if len(loaded.Projects) != 2 || loaded.Projects[0].ID != "proj-1" || loaded.Projects[1].ID != "proj-2" {
			t.Fatalf("restored projects = %+v, want %+v", loaded.Projects, wantProjects)
		}
		if loaded.Cache == nil || len(loaded.Cache.Entries) != 1 || loaded.Cache.Entries[0].Name != "Synthetic runtime" {
			t.Fatalf("restored cache = %+v", loaded.Cache)
		}

		man, err := ReadSplitManifest(dir)
		if err != nil {
			t.Fatalf("ReadSplitManifest: %v", err)
		}
		row, ok := man.Files[LedgerKBProjectsFile]
		if !ok || row.Records != 2 {
			t.Fatalf("manifest kb-projects row = %+v (ok=%v), want records=2", row, ok)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := splitSHA256Hex(raw); got != row.SHA256 {
			t.Fatalf("manifest sha256 = %s, disk = %s", row.SHA256, got)
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), st.Now()); err != nil {
			t.Fatalf("verifySplitStateStreaming after missing recovery: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
		if err != nil {
			t.Fatalf("reopen after missing recovery: %v", err)
		}
		defer reopened.Close()
		if len(reopened.S.Exits.Projects) != 2 || reopened.S.Exits.Projects[1].Name != "Synthetic Beta" {
			t.Fatalf("reopened projects = %+v, want %+v", reopened.S.Exits.Projects, wantProjects)
		}
	})

	t.Run("missing_unloaded_store_fails_closed", func(t *testing.T) {
		dir := t.TempDir()
		unloaded := &Store{Dir: dir}
		changed, err := unloaded.UpdateKBProjectsFile(nil, cache)
		if err == nil || changed {
			t.Fatalf("UpdateKBProjectsFile on unloaded store with missing file: changed=%v err=%v, want false, error", changed, err)
		}
		if _, statErr := os.Stat(kbLedgerPath(t, dir)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("unloaded store created missing file: %v", statErr)
		}
	})

	badCases := []struct {
		name   string
		mutate func(t *testing.T, path string)
	}{
		{
			name: "corrupt",
			mutate: func(t *testing.T, path string) {
				if err := os.WriteFile(path, []byte("not valid json !!!"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "truncated_half",
			mutate: func(t *testing.T, path string) {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw[:len(raw)/2], 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "truncated_empty",
			mutate: func(t *testing.T, path string) {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := buildSplitStoreWithProjects(t, wantProjects)
			st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			path := kbLedgerPath(t, dir)
			manPath := filepath.Join(dir, SplitManifestName)
			manBefore, err := os.ReadFile(manPath)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, path)
			fileBefore, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			changed, err := st.UpdateKBProjectsFile(nil, cache)
			if err == nil {
				t.Fatalf("UpdateKBProjectsFile succeeded on %s file, want error", tc.name)
			}
			if changed {
				t.Fatalf("UpdateKBProjectsFile reported changed=true on %s file", tc.name)
			}
			if got := st.KBProjectsWriteCount(); got != 0 {
				t.Fatalf("KBProjectsWriteCount = %d on %s file, want 0", got, tc.name)
			}

			fileAfter, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(fileBefore, fileAfter) {
				t.Fatalf("file overwritten on %s update: before=%q after=%q", tc.name, fileBefore, fileAfter)
			}
			manAfter, err := os.ReadFile(manPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(manBefore, manAfter) {
				t.Fatalf("split manifest updated on %s failure", tc.name)
			}
		})
	}
}
