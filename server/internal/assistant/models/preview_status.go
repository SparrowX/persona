package models

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PreviewErrorStatus separates deterministic resolve/fit refusals from operational read failures.
// Candidate-source failures keep their separate candidates_error fallback and never come through here.
func PreviewErrorStatus(err error) int {
	var re *rpc.Error
	if errors.As(err, &re) {
		return http.StatusBadRequest
	}
	var lr *assistantwire.LaunchRefusalError
	if errors.As(err, &lr) {
		return http.StatusBadRequest
	}
	var msg *i18n.Message
	if errors.As(err, &msg) {
		if strings.HasPrefix(msg.Key, "external-adapter.") || strings.HasPrefix(msg.Key, "assistant-execution.launch_") {
			return http.StatusBadRequest
		}
		switch msg.Key {
		case "assistant-model_profiles.err_active_profile_missing",
			"assistant-model_profiles.err_no_active_profile",
			"assistant-model_profiles.err_tier_not_found",
			"assistant-models.err_model_invalid",
			"assistant-models.err_not_launcher",
			"assistant-models.err_api_as_launcher",
			"assistant-tasks.launcher_not_on_machine",
			"assistant-tasks.launcher_kind_missing":
			return http.StatusBadRequest
		}
	}
	return http.StatusInternalServerError
}
