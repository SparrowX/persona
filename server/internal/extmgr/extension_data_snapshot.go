package extmgr

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/extwire"
)

// ExtensionDataSnapshot reads an installed extension's saved settings and, when readState is true, one named file
// from its private data directory. It is a generic host-owned migration seam: the caller supplies the extension id
// and filename, and a missing file is the extension's untouched empty state. The loader is never run, so reading a
// malformed file does not prune, rename or rewrite it.
func (h *Manager) ExtensionDataSnapshot(ctx context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if readState && (stateFile == "" || filepath.Base(stateFile) != stateFile) {
		return nil, errors.New("invalid extension data file name")
	}
	if h.extensions == nil {
		return nil, nil
	}
	p := h.extensions.reg.Snapshot(id)
	if p == nil {
		return nil, nil
	}
	v := &extwire.ExtensionDataSnapshot{StorageKey: p.Record.StorageKey(), Version: p.Record.Version,
		Enabled: p.Record.Enabled, Config: extwire.ExtensionConfigDocument(append([]byte(nil), p.Record.Config...))}
	if readState {
		b, err := os.ReadFile(filepath.Join(h.extensions.reg.DataDir(p.Record.ID), stateFile))
		if errors.Is(err, os.ErrNotExist) {
			b, err = []byte(`{}`), nil
		}
		if err != nil {
			return nil, errors.New("could not read the extension's data file")
		}
		v.State = extwire.ExtensionStateDocument(b)
	}
	return v, nil
}

// DisableExtensionData runs the normal dependent checks and stops and joins the extension process through the same
// switch as Settings. The expected storage key fences a changed installation. It writes the switch error itself and
// returns false when the extension remains enabled.
func (h *Manager) DisableExtensionData(w http.ResponseWriter, r *http.Request, id, storageKey, actor string) bool {
	if h.extensions == nil {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("extension is not installed"))
		return false
	}
	p := h.extensions.reg.Snapshot(id)
	if p == nil {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("extension is not installed"))
		return false
	}
	if p.Record.StorageKey() != storageKey {
		writeErrCode(w, http.StatusConflict, "extension_changed", errors.New("extension changed during import"))
		return false
	}
	if actor == "" {
		actor = "extension data import"
	}
	_, ok := h.switchExtension(w, r, p, false, false, actorOr(r, actor))
	return ok
}
