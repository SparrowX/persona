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
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// One-time startup reconciliation of item metadata written before body_state
// and source signals existed. The pass only fills missing fields: it never
// removes signals, replaces an explicit body state, or rewrites newer source
// metadata. A versioned marker makes a clean pass scan once per store version.
const (
	legacyItemReconcileMarker  = ".item-metadata-reconciled"
	legacyItemReconcileVersion = 1
)

// legacyItemReconcileKinds are the file-backed item kinds whose metadata this
// pass reconciles. Recordings, chats, people and projects use directories and
// their own metadata shapes.
var legacyItemReconcileKinds = []string{KindDoc, KindMeeting, KindEvent}

// ErrLegacyItemReconcile wraps the per-record errors of a failed pass. The
// completion marker stays absent so a later start retries the whole archive.
var ErrLegacyItemReconcile = errors.New("legacy item metadata reconciliation failed")

// legacyItemReconcileReport summarizes one pass. Skipped means the durable
// marker already covered this version, so no archive scan ran.
type legacyItemReconcileReport struct {
	Skipped       bool
	Scanned       int
	BodyStatesSet int
	AuthoredAdded int
	Writes        int
}

type legacyItemReconcileMarkerFile struct {
	Version     int       `json:"version"`
	CompletedAt time.Time `json:"completed_at"`
}

// ReconcileLegacyItemMetadata fills missing complete-body state and derives
// the authored signal for owner-proven legacy document records. It is safe to
// run repeatedly: a successful pass records a durable versioned marker, and
// every update rereads the current file under the item write lock before a
// conditional, field-preserving write.
func (e *Engine) ReconcileLegacyItemMetadata(ctx context.Context) (legacyItemReconcileReport, error) {
	var report legacyItemReconcileReport
	s := e.Store
	if s == nil || s.ReadOnly() {
		return report, nil
	}
	markerPath := filepath.Join(s.Dir, legacyItemReconcileMarker)
	if marker, ok := readLegacyItemReconcileMarker(markerPath); ok && marker.Version >= legacyItemReconcileVersion {
		report.Skipped = true
		return report, nil
	}

	var passErrs []error
	for _, kind := range legacyItemReconcileKinds {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		dir := filepath.Join(s.Dir, kind)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			// The directory itself is unreadable: no item can be proven complete.
			passErrs = append(passErrs, err)
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if filepath.Ext(name) != ".json" {
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			if err := ctx.Err(); err != nil {
				return report, err
			}
			bodySet, authoredSet, err := s.reconcileLegacyItemFile(kind, name, id)
			if err != nil {
				// Keep scanning siblings, but never claim completion while one
				// record is unreadable or its write failed.
				passErrs = append(passErrs, fmt.Errorf("%s/%s: %w", kind, id, err))
				continue
			}
			report.Scanned++
			if bodySet {
				report.BodyStatesSet++
			}
			if authoredSet {
				report.AuthoredAdded++
			}
			if bodySet || authoredSet {
				report.Writes++
			}
		}
	}
	if len(passErrs) > 0 {
		return report, errors.Join(append([]error{ErrLegacyItemReconcile}, passErrs...)...)
	}

	marker := legacyItemReconcileMarkerFile{Version: legacyItemReconcileVersion, CompletedAt: e.now().UTC()}
	if err := writeJSON(markerPath, marker); err != nil {
		return report, fmt.Errorf("write %s marker: %w", legacyItemReconcileMarker, err)
	}
	return report, nil
}

// readLegacyItemReconcileMarker returns the marker only when it parses. A
// missing, unreadable or malformed marker means the pass is due again.
func readLegacyItemReconcileMarker(path string) (legacyItemReconcileMarkerFile, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return legacyItemReconcileMarkerFile{}, false
	}
	var marker legacyItemReconcileMarkerFile
	if err := json.Unmarshal(raw, &marker); err != nil || marker.Version <= 0 {
		return legacyItemReconcileMarkerFile{}, false
	}
	return marker, true
}

// reconcileLegacyItemFile rereads one item under metaMu and applies only the
// missing fields the current content proves. The raw JSON object is the write
// base, so locked fields, provenance, content and every unknown key survive.
func (s *Store) reconcileLegacyItemFile(kind, fileName, id string) (bodySet, authoredSet bool, err error) {
	bodySet, authoredSet, wrote, err := s.writeLegacyItemReconcile(kind, fileName, id)
	if err != nil || !wrote {
		return bodySet, authoredSet, err
	}
	// Notify only after releasing the metadata lock: the change callback may
	// read the store itself, and putEntity follows the same lock ordering.
	s.notify(kind, id, "metadata")
	return bodySet, authoredSet, nil
}

func (s *Store) writeLegacyItemReconcile(kind, fileName, id string) (bodySet, authoredSet, wrote bool, err error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()

	path := filepath.Join(s.Dir, kind, fileName)
	rawBytes, exists, err := readRegularFileStrict(path)
	if err != nil {
		return false, false, false, err
	}
	if !exists {
		// Removed concurrently after enumeration: nothing to reconcile.
		return false, false, false, nil
	}
	var current map[string]json.RawMessage
	if err := json.Unmarshal(rawBytes, &current); err != nil {
		return false, false, false, err
	}
	var it Item
	if err := json.Unmarshal(rawBytes, &it); err != nil {
		return false, false, false, err
	}

	updates := legacyItemReconcileUpdates(&it)
	if len(updates) == 0 {
		return false, false, false, nil
	}
	if s.legacyItemWriteFault != nil {
		if faultErr := s.legacyItemWriteFault(kind, id); faultErr != nil {
			return false, false, false, faultErr
		}
	}
	for key, value := range updates {
		rawValue, marshalErr := json.Marshal(value)
		if marshalErr != nil {
			return false, false, false, marshalErr
		}
		current[key] = rawValue
	}
	if err := writeJSON(path, current); err != nil {
		return false, false, false, err
	}
	if _, ok := updates["body_state"]; ok {
		bodySet = true
	}
	if _, ok := updates["signals"]; ok {
		authoredSet = true
	}
	return bodySet, authoredSet, true, nil
}

// legacyItemReconcileUpdates computes the additive metadata repairs one record
// needs. It returns nil when the stored record already carries every field the
// pass could derive.
func legacyItemReconcileUpdates(it *Item) map[string]any {
	updates := map[string]any{}
	// Stored non-empty content proves the complete body is present. An explicit
	// body_state (including a terminal failure state) is never replaced.
	if it.BodyState == "" && it.Content != "" {
		updates["body_state"] = kbwire.BodyComplete
		if it.BodyBytes == 0 {
			updates["body_bytes"] = len(it.Content)
		}
	}
	if legacyItemOwnershipProven(it) && !slices.Contains(it.Signals, kbwire.SignalAuthored) {
		signals := slices.Clone(it.Signals)
		signals = append(signals, kbwire.SignalAuthored)
		updates["signals"] = signals
	}
	if len(updates) == 0 {
		return nil
	}
	return updates
}

// legacyItemOwnershipProven reports whether store-owned metadata establishes
// the owner's authorship. The writer field is the controlled-document owner;
// "user" is the same marker PutUserDoc records as the item source. Extension
// writers and connector sources do not prove owner authorship on their own.
func legacyItemOwnershipProven(it *Item) bool {
	if it.Kind != KindDoc {
		return false
	}
	if it.Writer != nil && it.Writer.By == UserWriter {
		return true
	}
	return it.Source == UserWriter
}
