package nodekit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	agyAuthRequiredRe = lazyre.New(`(?i)\bauth(?:entication)?[ _-]required\b`)
	safeLauncherRe    = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$`)
)

// BackendStartGrace returns the cancel grace window held on a workspace-backed runtime session.start.
func BackendStartGrace(hasBackendLaunch bool) time.Duration {
	if hasBackendLaunch {
		return 2 * time.Second
	}
	return 0
}

// PickLauncher returns own when known and non-empty, or "agy" as the fallback Antigravity launcher name.
func PickLauncher(own string, known bool) string {
	if known {
		if trimmed := strings.TrimSpace(own); trimmed != "" {
			return trimmed
		}
	}
	return "agy"
}

// SafeLauncherName returns launcher when it is a plain launcher/profile identifier without paths or whitespace.
func SafeLauncherName(launcher string) string {
	trimmed := strings.TrimSpace(launcher)
	if trimmed == "" || !safeLauncherRe.MatchString(trimmed) {
		return ""
	}
	return trimmed
}

// NormalizeAgyAuthError converts an Antigravity companion authentication refusal (including older
// companions that emit code:"auth_required" or uncoded "Authentication required" after wire.js drops
// numeric ACP -32000) into a sanitized proto.CodeAgyNotLoggedIn refusal with delivered:"none",
// retryable:false, and safe launcher metadata. Raw upstream RPC data is always discarded so provider
// payloads or paths never cross the boundary, and uncertain deliveries (delivered:"unknown"/"yes")
// are never downgraded.
func NormalizeAgyAuthError(isAgy bool, err error, launcher string) error {
	if !isAgy || err == nil {
		return err
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err
	}
	if len(re.Data) > 0 {
		var meta struct {
			Delivered string `json:"delivered"`
		}
		if json.Unmarshal(re.Data, &meta) == nil && (meta.Delivered == "unknown" || meta.Delivered == "yes") {
			return err
		}
	}
	matched := re.Code == proto.CodeAgyNotLoggedIn ||
		re.Code == "auth_required" ||
		(re.Code == "" && agyAuthRequiredRe.MatchString(re.Message))
	if !matched {
		return err
	}
	safe := SafeLauncherName(launcher)
	payload := map[string]any{
		"delivered": "none",
		"retryable": false,
	}
	msg := "Antigravity is not signed in on this computer; sign in before retrying. Nothing was sent."
	if safe != "" {
		payload["launcher"] = safe
		msg = fmt.Sprintf("Antigravity launcher %q is not signed in on this computer; sign in before retrying. Nothing was sent.", safe)
	}
	data, _ := json.Marshal(payload)
	return &rpc.Error{
		Code:    proto.CodeAgyNotLoggedIn,
		Message: msg,
		Data:    data,
	}
}
