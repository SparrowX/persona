package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Device routes are a device's own: its push registration, its session history and the notification
// prefs it wants. The hub root keeps the device registration and session store, the NotifyPrefs
// aggregate, the roster filtering and the Live Activity change signal; this file owns registration,
// body/query validation, the typed wire records, response orchestration and error mapping.

// PushRegistrationRequiredCode is the 409 code for a registration the hub retired; the app registers
// again (POST /api/v1/devices) before it retries. The root keeps the same constant as the white-box
// test seam.
const PushRegistrationRequiredCode = "push_registration_required"

const (
	deviceBodyLimit     = 16 << 10
	deviceSessionWindow = 14 * 24 * time.Hour
)

// deviceRegistrationResponse is POST /api/v1/devices' reply. The field order matches the old map
// body's sorted JSON keys (call, ok, push); call/push are omitted when the hub has no route for them.
type deviceRegistrationResponse struct {
	Call *push.Route `json:"call,omitempty"`
	OK   bool        `json:"ok"`
	Push *push.Route `json:"push,omitempty"`
}

// DevicePrefsView is GET/PUT /api/v1/devices/{id}/prefs' reply: the notification prefs plus the
// hub's timings, so the app can say what "long" means.
type DevicePrefsView = devicePrefsView

type devicePrefsView struct {
	Input            bool                     `json:"input"`
	Done             string                   `json:"done"`
	LiveActivity     bool                     `json:"live_activity"`
	LockDetails      bool                     `json:"lock_details"`
	Island           DevicePrefsIsland        `json:"island"`
	Translate        DevicePrefsTranslate     `json:"translate"`
	MuteWhileDesktop bool                     `json:"mute_while_desktop"`
	Look             *assistantwire.FleetLook `json:"look,omitempty"`
	Quiet            DevicePrefsQuiet         `json:"quiet"`
	MutedManagers    []string                 `json:"muted_managers"`
	Widgets          bool                     `json:"widgets,omitempty"`

	LongTurnSeconds  int `json:"long_turn_seconds"`
	DoneDelaySeconds int `json:"done_delay_seconds"`
}

// DevicePrefsIsland is the compact Dynamic Island picker (devicePrefsView.island).
type DevicePrefsIsland = devicePrefsIsland

type devicePrefsIsland struct {
	Preset  string `json:"preset"`
	Left    string `json:"left,omitempty"`
	Right   string `json:"right,omitempty"`
	Machine string `json:"machine,omitempty"`
}

// DevicePrefsTranslate mirrors Settings › Translation (devicePrefsView.translate).
type DevicePrefsTranslate = devicePrefsTranslate

type devicePrefsTranslate struct {
	Enabled bool   `json:"enabled"`
	Target  string `json:"target,omitempty"`
	Mail    bool   `json:"mail"`
}

// DevicePrefsQuiet is a device's quiet-hours window (devicePrefsView.quiet).
type DevicePrefsQuiet = devicePrefsQuiet

type devicePrefsQuiet struct {
	Enabled bool   `json:"enabled"`
	Start   string `json:"start"`
	End     string `json:"end"`
	TZ      string `json:"tz,omitempty"`
}

// InvalidDevicePrefsError carries the request body's own decode or validation failure (400), as
// distinct from the store error the edit transaction returned.
type InvalidDevicePrefsError = invalidDevicePrefsError

type invalidDevicePrefsError struct {
	Err error
}

func (e *invalidDevicePrefsError) Error() string { return e.Err.Error() }
func (e *invalidDevicePrefsError) Unwrap() error { return e.Err }

// DeviceRoutesDeps binds the four device routes to the hub root.
type DeviceRoutesDeps = deviceRoutesDeps

type deviceRoutesDeps struct {
	// Principal reads the authenticated credential id from the request context.
	Principal func(r *http.Request) Principal
	// Register persists one push registration; a revoked credential is a 401, a retired registration a 409.
	Register func(ctx context.Context, d db.Device) error
	// IsCredentialRevoked classifies a registration/prefs error the credential core already knows.
	IsCredentialRevoked func(err error) bool
	// PushRoute and CallRoute report the device's push and urgent-call way, when known.
	PushRoute func(deviceID string) (push.Route, bool)
	CallRoute func(deviceID string) (push.Route, bool)

	// DeviceSessions returns the device's session history; a nil store answers an empty history.
	DeviceSessions func(ctx context.Context, deviceID string, since, now time.Time) (db.DeviceSessionHistory, error)

	// Prefs returns the current prefs view for one device.
	Prefs func(deviceID string) DevicePrefsView
	// EditPrefs merges the raw request patch into the stored prefs under the prefs edit lock, validates it and
	// filters muted managers to the roster. A non-nil *InvalidDevicePrefsError is a 400 body failure.
	EditPrefs func(ctx context.Context, deviceID, actorID string, body json.RawMessage) (DevicePrefsView, error)
}

// RegisterDeviceRoutes mounts the four device routes on the protected app api mux, at the same call
// point in registerAPIRoutes as the old h.deviceRoutes registrar.
func RegisterDeviceRoutes(mux *http.ServeMux, d DeviceRoutesDeps) {
	mux.HandleFunc("POST /api/v1/devices", func(w http.ResponseWriter, r *http.Request) {
		var dev db.Device
		if err := decodeJSONBody(w, r, &dev, deviceBodyLimit); err != nil || dev.DeviceID == "" {
			writeBodyErr(w, err, errors.New("device_id is required"))
			return
		}
		// Both name the device token that registered it: credential_id picks the phone a tool call or wake goes to,
		// credential stops the pushes when it is revoked (Pusher.signedOut).
		dev.Locale = string(i18n.Resolve(dev.Locale)) // its pushes' language; "" (an older app) is the user's
		dev.CredentialID = d.Principal(r).ID
		dev.Credential = dev.CredentialID
		if err := d.Register(r.Context(), dev); err != nil {
			if d.IsCredentialRevoked(err) {
				writeErr(w, http.StatusUnauthorized, err)
				return
			}
			if errors.Is(err, db.ErrPushRegistrationConflict) {
				writeErr(w, http.StatusConflict, i18n.Err("http-status.conflict"))
				return
			}
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		resp := deviceRegistrationResponse{OK: true}
		if route, ok := d.PushRoute(dev.DeviceID); ok {
			resp.Push = &route // the app's Settings › Notifications says which way, or why none (#5998)
		}
		if route, ok := d.CallRoute(dev.DeviceID); ok {
			resp.Call = &route // whether urgent calls can ring it (urgent_call.go), for Settings › Urgent calls
		}
		writeJSON(w, resp)
	})

	mux.HandleFunc("GET /api/v1/devices/{id}/sessions", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		since := now.Add(-24 * time.Hour)
		if raw := r.URL.Query().Get("since"); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil || parsed.After(now) {
				writeErr(w, http.StatusBadRequest, errors.New("since must be an RFC3339 timestamp no later than now"))
				return
			}
			since = parsed
		}
		if since.Before(now.Add(-deviceSessionWindow)) {
			since = now.Add(-deviceSessionWindow)
		}
		history, err := d.DeviceSessions(r.Context(), r.PathValue("id"), since, now)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, history)
	})

	// Which pushes this device wants (notify.go NotifyPrefs); the app's Settings › Notifications.
	mux.HandleFunc("GET /api/v1/devices/{id}/prefs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, d.Prefs(r.PathValue("id")))
	})

	mux.HandleFunc("PUT /api/v1/devices/{id}/prefs", func(w http.ResponseWriter, r *http.Request) {
		// The body is read before the settings are, so a slow upload holds no other change of them.
		var body json.RawMessage
		if err := decodeJSONBody(w, r, &body, deviceBodyLimit); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		view, err := d.EditPrefs(r.Context(), r.PathValue("id"), d.Principal(r).ID, body)
		if err != nil {
			var invalid *invalidDevicePrefsError
			if errors.As(err, &invalid) {
				writeErr(w, http.StatusBadRequest, invalid.Err)
				return
			}
			if d.IsCredentialRevoked(err) {
				writeErr(w, http.StatusUnauthorized, err)
				return
			}
			if errors.Is(err, db.ErrPushRegistrationConflict) {
				// The registration this id names was retired (its credential revoked, inactive): the app registers again.
				writeErrCode(w, http.StatusConflict, PushRegistrationRequiredCode, i18n.Err("push.registration_required"))
				return
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, view)
	})
}
