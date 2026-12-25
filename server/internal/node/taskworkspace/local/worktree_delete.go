package local

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	deletePreviewConfirmTTL = 10 * time.Minute
	deletePreviewRetainTTL  = 24 * time.Hour
)

// Preview records are deliberately ephemeral: a node restart invalidates confirmation, never authorizes a retry.
// A dispatched token is retained for read-only reconciliation and cannot dispatch a second removal.
type deletePreviewStore struct {
	mu       sync.Mutex
	previews map[string]*DeletePreviewEntry
	now      func() time.Time
}

func (s *deletePreviewStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// SetDeletePreviewClock replaces the clock used to timestamp and expire deletion previews (for tests).
func (s *State) SetDeletePreviewClock(now func() time.Time) {
	s.deletePreviews.mu.Lock()
	s.deletePreviews.now = now
	s.deletePreviews.mu.Unlock()
}

// WorktreeDeleteSnapshot captures the filesystem and Git working-tree identity
// observed during a deletion preview so confirmation can reject stale checkouts.
type WorktreeDeleteSnapshot struct {
	pathInfo   os.FileInfo
	gitInfo    os.FileInfo
	dirtyState string
	dirty      int
}

// Dirty returns the count of dirty status entries observed at inspection time.
func (s WorktreeDeleteSnapshot) Dirty() int { return s.dirty }

// SameCheckout reports whether other represents the same checkout directory,
// Git admin directory (when present), and working-tree digest as s.
func (s WorktreeDeleteSnapshot) SameCheckout(other WorktreeDeleteSnapshot) bool {
	if s.pathInfo == nil || other.pathInfo == nil || !os.SameFile(s.pathInfo, other.pathInfo) {
		return false
	}
	if s.gitInfo != nil && (other.gitInfo == nil || !os.SameFile(s.gitInfo, other.gitInfo)) {
		return false
	}
	return s.dirtyState == other.dirtyState
}

// DeletePreviewEntry holds one ephemeral deletion confirmation preview bound to a node's State.
type DeletePreviewEntry struct {
	snapshot   WorktreeDeleteSnapshot
	created    time.Time
	dispatched bool
	requester  string // device identity supplied by the authenticated hub on a Herdr preview
	revoked    bool   // an undispatched token surrendered by that device
	payload    any
}

// Snapshot returns the filesystem and Git state captured when the preview was created.
func (e *DeletePreviewEntry) Snapshot() WorktreeDeleteSnapshot { return e.snapshot }

// Payload returns the host-specific deletion target bound to this preview.
func (e *DeletePreviewEntry) Payload() any { return e.payload }

// ValidateDeleteInput rejects malformed preview or revoke-preview request flag combinations.
func ValidateDeleteInput(ctx context.Context, kind string, preview, reconcile, revokePreview bool, token string, force, deleteBranch, closeOnly bool) error {
	if revokePreview && (kind != "herdr" || !reconcile || preview || token == "" || force || deleteBranch || closeOnly) {
		return ComposerError(ctx, "preview_invalid")
	}
	if preview && (reconcile || token != "" || force || deleteBranch) {
		return ComposerError(ctx, "preview_invalid")
	}
	return nil
}

// RememberDeletePreview mints a random confirmation token for snapshot/payload and evicts records older than 24h.
func (n *Service) RememberDeletePreview(snapshot WorktreeDeleteSnapshot, requester string, payload any) (string, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	key := hex.EncodeToString(token[:])
	store := &n.state.deletePreviews
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.currentTime()
	if store.previews == nil {
		store.previews = map[string]*DeletePreviewEntry{}
	}
	for k, old := range store.previews {
		if now.Sub(old.created) > deletePreviewRetainTTL {
			delete(store.previews, k)
		}
	}
	store.previews[key] = &DeletePreviewEntry{
		snapshot:  snapshot,
		created:   now,
		requester: requester,
		payload:   payload,
	}
	return key, nil
}

// LookupDeletePreview retrieves a retained (<= 24h) preview entry and reports whether it was already dispatched.
func (n *Service) LookupDeletePreview(token string) (*DeletePreviewEntry, bool) {
	store := &n.state.deletePreviews
	store.mu.Lock()
	defer store.mu.Unlock()
	entry := store.previews[token]
	if entry == nil || store.currentTime().Sub(entry.created) > deletePreviewRetainTTL {
		return nil, false
	}
	return entry, entry.dispatched
}

// PreviewFresh reports whether entry is still within the 10-minute confirmation window.
func (n *Service) PreviewFresh(entry *DeletePreviewEntry) bool {
	if entry == nil {
		return false
	}
	store := &n.state.deletePreviews
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.currentTime().Sub(entry.created) <= deletePreviewConfirmTTL
}

// ClaimDeleteDispatch atomically transitions entry to dispatched once, fencing revoked or already-dispatched previews.
func (n *Service) ClaimDeleteDispatch(ctx context.Context, entry *DeletePreviewEntry) error {
	store := &n.state.deletePreviews
	store.mu.Lock()
	defer store.mu.Unlock()
	if entry.revoked {
		return ComposerError(ctx, "preview_stale")
	}
	if entry.dispatched {
		return ComposerError(ctx, "delete_dispatched")
	}
	entry.dispatched = true
	return nil
}

// CheckHerdrDeletePreview validates a retained Herdr preview token under the preview lock,
// enforces device ownership on revoke requests, and atomically marks undispatched tokens as revoked.
func (n *Service) CheckHerdrDeletePreview(ctx context.Context, token, requester string, revoke bool, match func(payload any) bool) (*DeletePreviewEntry, bool, bool, bool, error) {
	store := &n.state.deletePreviews
	store.mu.Lock()
	defer store.mu.Unlock()
	prior := store.previews[token]
	if prior == nil || !match(prior.payload) || store.currentTime().Sub(prior.created) > deletePreviewRetainTTL {
		return nil, false, false, false, ComposerError(ctx, "preview_required")
	}
	owned := prior.requester != "" && prior.requester == requester
	if revoke && prior.requester != "" && !owned {
		return nil, false, false, false, ComposerError(ctx, "preview_required")
	}
	if revoke && owned && !prior.dispatched {
		prior.revoked = true
	}
	return prior, owned, prior.revoked, prior.dispatched, nil
}

// InspectWorktreeDeletion verifies that path is a non-symlink directory (and, when not folder-only,
// a linked Git worktree rather than the main checkout) and hashes HEAD, status, diff, and untracked files.
func InspectWorktreeDeletion(ctx context.Context, path string, folder bool) (WorktreeDeleteSnapshot, error) {
	var snap WorktreeDeleteSnapshot
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return snap, ComposerError(ctx, "identity_unavailable")
	}
	snap.pathInfo = info
	if folder {
		return snap, nil
	}
	gitDir, err := AbsGit(ctx, path, "--git-dir")
	if err != nil {
		return snap, err
	}
	common, err := AbsGit(ctx, path, "--git-common-dir")
	if err != nil {
		return snap, err
	}
	if gitDir == common {
		return snap, ComposerError(ctx, "main_checkout")
	}
	snap.gitInfo, err = os.Stat(gitDir)
	if err != nil {
		return snap, err
	}
	status, err := Git(ctx, path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return snap, err
	}
	if strings.TrimSpace(status) != "" {
		snap.dirty = len(strings.Split(strings.TrimSpace(status), "\n"))
	}
	diff, err := Git(ctx, path, "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
	if err != nil {
		return snap, err
	}
	untracked, err := Git(ctx, path, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return snap, err
	}
	head, err := Git(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return snap, err
	}
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "%s\x00%s\x00%s\x00", head, status, diff)
	for _, name := range strings.Split(untracked, "\x00") {
		if name == "" {
			continue
		}
		full := filepath.Join(path, name)
		stat, err := os.Lstat(full)
		if err != nil {
			return snap, err
		}
		_, _ = fmt.Fprintf(sum, "%s\x00%s\x00", name, stat.Mode())
		if stat.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			if err != nil {
				return snap, err
			}
			_, _ = io.WriteString(sum, target)
		} else if stat.Mode().IsRegular() {
			file, err := os.Open(full)
			if err != nil {
				return snap, err
			}
			_, err = io.Copy(sum, file)
			_ = file.Close()
			if err != nil {
				return snap, err
			}
		} else {
			return snap, ComposerError(ctx, "identity_unavailable")
		}
		_, _ = io.WriteString(sum, "\x00")
	}
	snap.dirtyState = hex.EncodeToString(sum.Sum(nil))
	return snap, nil
}
