package models_test

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestStartDefaultsPreviewExternalRefusalsAreBadRequests(t *testing.T) {
	for _, key := range []string{
		"purpose_unsupported", "target_not_found", "credentials_missing", "platform_unsupported", "runtime_unsupported",
	} {
		if got := models.PreviewErrorStatus(i18n.Err("external-adapter." + key)); got != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", key, got)
		}
	}
	if got := models.PreviewErrorStatus(i18n.Err("assistant-models.err_no_database")); got != http.StatusInternalServerError {
		t.Errorf("database read failure: status=%d, want 500", got)
	}
}
