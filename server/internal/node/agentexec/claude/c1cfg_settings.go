package claude

import (
	"encoding/json"
	"fmt"
	"os"
)

// ReadSettingsRaw reads a Claude settings JSON object as typed raw JSON values.
// A missing file yields an empty (non-nil) map so callers can distinguish "no
// file" from a file holding JSON null (which decodes to a nil map). A present
// but invalid document is returned as an error tagged with its path. The
// execution-domain payload ratchet keeps this package free of map[string]any,
// so values stay json.RawMessage; callers that need decoded values use
// RawSettingValue, and the node root adapts the map for its generic helpers.
func ReadSettingsRaw(path string) (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	}
	return raw, nil
}
