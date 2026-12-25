package push

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// pushRegistrationRequiredCode is the 409 code for a registration the hub retired; the root's
// pushRegistrationRequired alias names the same wire value (httpauth.PushRegistrationRequiredCode),
// which this package cannot import because httpauth mounts push's own registrars.
const pushRegistrationRequiredCode = "push_registration_required"

// LiveActivityDeps binds the two Live Activity and fleet routes to the hub root's activity store,
// token ending and fleet snapshot. The root keeps the row lock, persistence, push delivery and fleet
// computation behind these narrow function ports; this package owns registration, request parsing,
// the update rules, error mapping and response framing. Exported alias over the unexported record keeps
// the application layer at zero app-exported-record growth.
type LiveActivityDeps = liveActivityDeps

type liveActivityDeps struct {
	// UpdateContext changes one device's Live Activity row, bounded by the request context.
	UpdateContext func(ctx context.Context, deviceID string, fn func(*db.LiveActivity)) error
	// EndToken ends the activity behind token on device at the given time (one replaced or retired activity).
	EndToken func(deviceID, token string, at time.Time)
	// Now is the hub clock the route stamps replacements with.
	Now func() time.Time
	// FleetState returns the current fleet state with its Stats already filled.
	FleetState func() assistantwire.FleetState
}

// liveActivityReportBody is POST /api/v1/devices/{id}/live-activity's JSON body.
type liveActivityReportBody struct {
	ActivityID       string `json:"activity_id"`
	PushToken        string `json:"push_token"`
	PushToStartToken string `json:"push_to_start_token"`
	Ended            bool   `json:"ended"`
}

type liveActivityOKResponse struct {
	OK bool `json:"ok"`
}

type fleetResponse struct {
	Fleet assistantwire.FleetState `json:"fleet"`
}

// RegisterLiveActivityRoutes mounts POST /api/v1/devices/{id}/live-activity and GET /api/v1/fleet
// on the protected app api mux, at the same point in registerAPIRoutes as the old
// register(h.live.routes, ...) call.
func RegisterLiveActivityRoutes(api *http.ServeMux, d LiveActivityDeps) {
	// The app reports its activity's push token (it rotates), the push-to-start token, or that the activity ended.
	api.HandleFunc("POST /api/v1/devices/{id}/live-activity", func(w http.ResponseWriter, r *http.Request) {
		var body liveActivityReportBody
		if err := decodeJSONBody(w, r, &body, 16<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		var replaced string // the token of the activity this report's activity takes over from (#12982)
		err := d.UpdateContext(r.Context(), r.PathValue("id"), func(v *db.LiveActivity) {
			if body.PushToStartToken != "" {
				v.PushToStartToken = body.PushToStartToken
			}
			switch {
			case body.Ended:
				if body.ActivityID == "" || body.ActivityID == v.ActivityID {
					v.ActivityID, v.PushToken = "", ""
				}
			case body.PushToken != "":
				if body.ActivityID != v.ActivityID {
					v.StartedAt = time.Now().UTC()
					if v.ActivityID != "" && v.PushToken != "" && v.PushToken != body.PushToken {
						replaced = v.PushToken
					}
				}
				v.ActivityID, v.PushToken = body.ActivityID, body.PushToken
			}
		})
		if errors.Is(err, db.ErrPushRegistrationConflict) {
			writeErrCode(w, http.StatusConflict, pushRegistrationRequiredCode, i18n.Err("push.registration_required"))
			return
		}
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if replaced != "" {
			// One card per phone: the hub updates only the newest activity, so the one before it would sit frozen
			// beside it, "Waiting for hub update…", until iOS removed it hours later.
			d.EndToken(r.PathValue("id"), replaced, d.Now())
		}
		apierr.WriteJSON(w, liveActivityOKResponse{OK: true})
	})
	// The current state, for the app to start or refresh its activity while it is open.
	api.HandleFunc("GET /api/v1/fleet", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, fleetResponse{Fleet: d.FleetState()})
	})
}
