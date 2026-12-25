package healthhost

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	waterExtensionID = "water"
	waterStateFile   = "water.json"
)

// ExtensionDataSource is the generic extension-registry seam used by the legacy Water migration. extmgr knows only
// the requested installation id and data filename; Health owns those values here.
type ExtensionDataSource interface {
	ExtensionDataSnapshot(ctx context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error)
	DisableExtensionData(w http.ResponseWriter, r *http.Request, id, storageKey, actor string) bool
}

type waterExtensions struct {
	source ExtensionDataSource
}

// NewWaterExtensions adapts the generic extension seam, while preserving an existing WaterExtensions test or module
// implementation. It returns nil when this composition offers no extension data source.
func NewWaterExtensions(source any) WaterExtensions {
	if water, ok := source.(WaterExtensions); ok {
		return water
	}
	extensions, ok := source.(ExtensionDataSource)
	if !ok {
		return nil
	}
	return waterExtensions{source: extensions}
}

func (w waterExtensions) WaterExtension(ctx context.Context, readState bool) (*assistantwire.WaterExtension, error) {
	snapshot, err := w.source.ExtensionDataSnapshot(ctx, waterExtensionID, waterStateFile, readState)
	if err != nil || snapshot == nil {
		return nil, err
	}
	return &assistantwire.WaterExtension{
		StorageKey: snapshot.StorageKey,
		Version:    snapshot.Version,
		Enabled:    snapshot.Enabled,
		Config:     json.RawMessage(snapshot.Config),
		State:      json.RawMessage(snapshot.State),
	}, nil
}

func (w waterExtensions) DisableWaterExtension(rw http.ResponseWriter, r *http.Request, storageKey string) bool {
	return w.source.DisableExtensionData(rw, r, waterExtensionID, storageKey, "Health water import")
}
