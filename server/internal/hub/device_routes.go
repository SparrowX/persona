package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// pushRegistrationRequired: a device's prefs or Live Activity write names a push registration the hub retired; the
// app registers again (POST /api/v1/devices) before it retries. The code is owned by httpauth; the alias keeps the
// in-package test seam.
const pushRegistrationRequired = httpauth.PushRegistrationRequiredCode

// deviceRoutes mounts the device registration, session and prefs routes in httpauth at the same point in
// registerAPIRoutes as before. The root keeps registration/session storage, the NotifyPrefs aggregate and the
// Live Activity change signal.
func (h *Hub) deviceRoutes(api *http.ServeMux) {
	httpauth.RegisterDeviceRoutes(api, h.deviceRouteDeps())
}

func (h *Hub) deviceRouteDeps() httpauth.DeviceRoutesDeps {
	return httpauth.DeviceRoutesDeps{
		Principal: func(r *http.Request) httpauth.Principal {
			p := principalOf(r.Context())
			return httpauth.Principal{ID: p.ID, Role: p.Role}
		},
		Register:            h.push.registerContext,
		IsCredentialRevoked: func(err error) bool { return errors.Is(err, errCredentialRevoked) },
		PushRoute:           h.push.routeOfID,
		CallRoute:           h.push.callRouteOfID,
		DeviceSessions:      h.deviceSessions,
		Prefs:               h.devicePrefsView,
		EditPrefs:           h.editDevicePrefs,
	}
}

// deviceSessions is the store read behind GET /api/v1/devices/{id}/sessions; a missing store answers
// an empty history (the HTTP validation lives in httpauth).
func (h *Hub) deviceSessions(ctx context.Context, id string, since, now time.Time) (db.DeviceSessionHistory, error) {
	if h.store == nil {
		return db.DeviceSessionHistory{Sessions: []db.DeviceSession{}}, nil
	}
	return h.store.DeviceSessions(ctx, id, since, now)
}

func (h *Hub) devicePrefsView(deviceID string) httpauth.DevicePrefsView {
	return h.prefsViewWire(h.push.prefs(deviceID))
}

// prefsViewWire maps the stored NotifyPrefs onto the httpauth wire record, adding the hub's timings so the app can say
// what "long" means. Field order matches the old anonymous view struct's JSON.
func (h *Hub) prefsViewWire(p NotifyPrefs) httpauth.DevicePrefsView {
	return httpauth.DevicePrefsView{
		Input:            p.Input,
		Done:             p.Done,
		LiveActivity:     p.LiveActivity,
		LockDetails:      p.LockDetails,
		Island:           httpauth.DevicePrefsIsland{Preset: p.Island.Preset, Left: p.Island.Left, Right: p.Island.Right, Machine: p.Island.Machine},
		Translate:        httpauth.DevicePrefsTranslate{Enabled: p.Translate.Enabled, Target: p.Translate.Target, Mail: p.Translate.Mail},
		MuteWhileDesktop: p.MuteWhileDesktop,
		Look:             p.Look,
		Quiet:            httpauth.DevicePrefsQuiet{Enabled: p.Quiet.Enabled, Start: p.Quiet.Start, End: p.Quiet.End, TZ: p.Quiet.TZ},
		MutedManagers:    p.MutedManagers,
		Widgets:          p.Widgets,
		LongTurnSeconds:  int(h.cfg.Notify.longTurn().Seconds()),
		DoneDelaySeconds: int(h.cfg.Notify.doneDelay().Seconds()),
	}
}

// editDevicePrefs merges the request patch into the stored prefs under the edit lock, validates it and filters the
// muted managers to the roster. A body/validation failure is carried as InvalidDevicePrefsError for the 400 mapping;
// the Live Activity signal runs only after the store write succeeds, as before.
func (h *Hub) editDevicePrefs(ctx context.Context, id, actorID string, body json.RawMessage) (httpauth.DevicePrefsView, error) {
	var bad error // the body's: 400; any other error is the store's
	before, prefs, err := h.push.editPrefs(id, actorID, func(prefs *NotifyPrefs) error {
		if bad = json.Unmarshal(body, prefs); bad == nil {
			bad = prefs.Quiet.validate()
		}
		if bad != nil {
			return bad
		}
		// only the roster's managers: a removed one's id would hold one of the 64 places for good (notify.go)
		prefs.MutedManagers = h.rosterManagers(ctx, prefs.MutedManagers)
		return nil
	})
	if bad != nil {
		return httpauth.DevicePrefsView{}, &httpauth.InvalidDevicePrefsError{Err: bad}
	}
	if err != nil {
		return httpauth.DevicePrefsView{}, err
	}
	h.live.settingsChanged(id, before, prefs)
	return h.prefsViewWire(prefs), nil
}
