package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// KBProjectCacheEntry is one project's resolved metadata plus the list observation it came from. It is
// performance data only: Projects remains the authoritative exit-project list and is what state snapshots hash.
type KBProjectCacheEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases,omitempty"`
	Dirs          []string `json:"dirs,omitempty"`
	MergedInto    string   `json:"merged_into,omitempty"`
	ListUpdatedAt string   `json:"list_updated_at,omitempty"`
	FetchedAt     string   `json:"fetched_at,omitempty"`
}

// KBProjectsCache is the persistent incremental project resolution cache. FullReconciledAt is the last complete
// refresh: until it ages out, an unchanged list row needs no entity Get.
type KBProjectsCache struct {
	FullReconciledAt string                `json:"full_reconciled_at,omitempty"`
	Entries          []KBProjectCacheEntry `json:"entries,omitempty"`
}

// KBProjectsFile is ledger/kb-projects.json. The split store owns Projects; Cache is maintained by the source
// refresh path and preserved across ordinary state saves.
type KBProjectsFile struct {
	Projects []entry.KBProject `json:"projects"`
	Cache    *KBProjectsCache  `json:"cache,omitempty"`
}

// LoadKBProjectsFile reads the project ledger file. A missing or empty file is an empty value.
func LoadKBProjectsFile(dir string) (*KBProjectsFile, error) {
	f := &KBProjectsFile{}
	if dir == "" {
		return f, nil
	}
	b, err := os.ReadFile(splitPath(dir, LedgerKBProjectsFile))
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(b, f); err != nil {
		return nil, err
	}
	return f, nil
}

// kbProjectsCacheBusinessEqual reports whether two caches carry identical
// business metadata, ignoring refresh-only timestamps (FullReconciledAt and
// per-entry FetchedAt) and input slice order.
func kbProjectsCacheBusinessEqual(a, b *KBProjectsCache) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if len(a.Entries) != len(b.Entries) {
		return false
	}
	ae := make([]KBProjectCacheEntry, len(a.Entries))
	be := make([]KBProjectCacheEntry, len(b.Entries))
	copy(ae, a.Entries)
	copy(be, b.Entries)
	sort.Slice(ae, func(i, j int) bool { return ae[i].ID < ae[j].ID })
	sort.Slice(be, func(i, j int) bool { return be[i].ID < be[j].ID })
	for i := range ae {
		if ae[i].ID != be[i].ID ||
			ae[i].Name != be[i].Name ||
			ae[i].MergedInto != be[i].MergedInto ||
			ae[i].ListUpdatedAt != be[i].ListUpdatedAt ||
			!slices.Equal(ae[i].Aliases, be[i].Aliases) ||
			!slices.Equal(ae[i].Dirs, be[i].Dirs) {
			return false
		}
	}
	return true
}

// KBProjectsWriteCount reports the number of actual atomic ledger replacements
// since the store opened (test and observability hook).
func (s *Store) KBProjectsWriteCount() int64 {
	if s == nil {
		return 0
	}
	return s.kbWrites.Load()
}

// UpdateKBProjectsFile updates only the performance cache in the project ledger.
// The authoritative Projects slice is always preserved: source refreshes that do
// not hold the store lock must never change it. It obeys txnActive, short-circuits
// without writing when business fields are unchanged (timestamp-only refreshes do
// not rewrite disk), and synchronizes the split manifest row when a write occurs.
// Callers must hold no store lock; saveMu serializes the write.
func (s *Store) UpdateKBProjectsFile(_ []entry.KBProject, cache *KBProjectsCache) (bool, error) {
	if s == nil || s.Dir == "" || cache == nil {
		return false, nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.txnActive.Load() {
		return false, ErrTxnActive
	}
	path := splitPath(s.Dir, LedgerKBProjectsFile)
	raw, err := os.ReadFile(path)
	existing := &KBProjectsFile{}
	fileValid := false
	switch {
	case errors.Is(err, os.ErrNotExist):
		if !s.kbProjectsLoaded {
			return false, fmt.Errorf("store: %s is missing and in-memory projects are not loaded", LedgerKBProjectsFile)
		}
		if s.split != nil && len(s.kbProjects) == 0 {
			if row, ok := s.split.files[LedgerKBProjectsFile]; ok && row.Records > 0 {
				return false, fmt.Errorf("store: %s is missing and in-memory projects are empty (manifest expects %d)", LedgerKBProjectsFile, row.Records)
			}
		}
		existing.Projects = s.kbProjects
	case err != nil:
		return false, err
	default:
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return false, fmt.Errorf("store: %s is empty or invalid JSON", LedgerKBProjectsFile)
		}
		if uerr := json.Unmarshal(trimmed, existing); uerr != nil {
			return false, fmt.Errorf("store: parse %s: %w", LedgerKBProjectsFile, uerr)
		}
		fileValid = true
	}
	if fileValid && kbProjectsCacheBusinessEqual(existing.Cache, cache) {
		return false, nil
	}
	existing.Cache = cache
	b, err := encodeJSONValue(existing)
	if err != nil {
		return false, err
	}
	if fileValid && bytes.Equal(bytes.TrimSpace(raw), bytes.TrimSpace(b)) {
		return false, nil
	}
	if err := s.commitKBProjectsWriteLocked(b, len(existing.Projects)); err != nil {
		return true, err
	}
	return true, nil
}

// commitKBProjectsWriteLocked atomically replaces the project ledger and
// synchronizes its split-manifest row. The caller holds saveMu.
func (s *Store) commitKBProjectsWriteLocked(b []byte, records int) error {
	path := splitPath(s.Dir, LedgerKBProjectsFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := writeAtomic(path, b); err != nil {
		return err
	}
	s.kbWrites.Add(1)

	if s.split == nil {
		return nil
	}
	rt := s.split
	sum := splitSHA256Hex(b)
	row := SplitFile{Bytes: int64(len(b)), Records: records, SHA256: sum}
	if rt.sums == nil {
		rt.sums = map[string]string{}
	}
	if rt.sizes == nil {
		rt.sizes = map[string]int64{}
	}
	if rt.files == nil {
		rt.files = map[string]SplitFile{}
	}
	rt.sums[LedgerKBProjectsFile] = sum
	rt.sizes[LedgerKBProjectsFile] = int64(len(b))
	rt.files[LedgerKBProjectsFile] = row
	if rt.man != nil {
		if err := rt.writeManifestLedgerRowUpdate(s.nowTime(), rt.man.Seq, LedgerKBProjectsFile, row); err != nil {
			return err
		}
	}
	return nil
}

// StageKBProjectsCache hands the daily pass's cache update to the Stage 5 ledger write. The cache is consumed once by
// writeSidecars; BeginTxn, AbortTxn and reload discard a value that cannot commit.
func (s *Store) StageKBProjectsCache(cache *KBProjectsCache) {
	if s == nil || cache == nil {
		return
	}
	cp := cloneKBProjectsCache(cache)
	s.saveMu.Lock()
	s.stagedKBCache = cp
	s.saveMu.Unlock()
}

func cloneKBProjectsCache(cache *KBProjectsCache) *KBProjectsCache {
	if cache == nil {
		return nil
	}
	cp := &KBProjectsCache{FullReconciledAt: cache.FullReconciledAt,
		Entries: make([]KBProjectCacheEntry, len(cache.Entries))}
	for i, ce := range cache.Entries {
		ce.Aliases = append([]string(nil), ce.Aliases...)
		ce.Dirs = append([]string(nil), ce.Dirs...)
		cp.Entries[i] = ce
	}
	return cp
}

// preserveKBProjectsCacheOnSave keeps the separately maintained cache when a state save rewrites Projects.
// Cache data never participates in state fingerprints or rehydration equality.
func preserveKBProjectsCacheOnSave(dir string, b []byte) []byte {
	old, err := LoadKBProjectsFile(dir)
	if err != nil || old == nil || old.Cache == nil {
		return b
	}
	return mergeKBProjectsCache(b, old.Cache)
}

// mergeKBProjectsCachePreservingUnchanged merges staged into b while keeping the
// existing on-disk cache timestamps when business fields did not change, so
// ordinary state saves do not churn ledger/kb-projects.json on timestamp-only refreshes.
func mergeKBProjectsCachePreservingUnchanged(dir string, b []byte, staged *KBProjectsCache) []byte {
	if staged == nil {
		return preserveKBProjectsCacheOnSave(dir, b)
	}
	if old, err := LoadKBProjectsFile(dir); err == nil && old != nil && old.Cache != nil &&
		kbProjectsCacheBusinessEqual(old.Cache, staged) {
		return mergeKBProjectsCache(b, old.Cache)
	}
	return mergeKBProjectsCache(b, staged)
}

func mergeKBProjectsCache(b []byte, cache *KBProjectsCache) []byte {
	if cache == nil {
		return b
	}
	var f KBProjectsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return b
	}
	f.Cache = cache
	nb, err := encodeJSONValue(&f)
	if err != nil {
		return b
	}
	return nb
}
