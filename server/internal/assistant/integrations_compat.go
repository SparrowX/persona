package assistant

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Older clients still read this field to choose their Settings view.
const integrationsV2CompatibilityValue = true

func acceptIntegrationsV2Write(w http.ResponseWriter, requested, expected *bool) bool {
	if requested == nil {
		return true
	}
	if !*requested {
		apierr.WriteCode(w, http.StatusConflict, "integrations_v2_graduated", i18n.Err("assistant-profile.integrations_v2_graduated"))
		return false
	}
	if expected != nil && *expected != integrationsV2CompatibilityValue {
		apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", i18n.Err("extension-status.settings_moved"))
		return false
	}
	return true
}

func channelExpectedRevision(raw json.RawMessage, snapshot string) (string, error) {
	if raw == nil {
		// Older editors use the snapshot captured before request decoding.
		return snapshot, nil
	}
	var revision string
	err := json.Unmarshal(raw, &revision)
	return revision, err
}
