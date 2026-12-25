package httpauth

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// The owner-only fleet-autonomy switch route. The hub root owns manager.json persistence, the
// per-change audit records and the manager update signal; this file owns the owner-device gate,
// request decoding, response records, orchestration and the refusal/error mapping.

// FleetAutonomyState is what the settings page shows and what it wrote.
type FleetAutonomyState = fleetAutonomyState

type fleetAutonomyState struct {
	// Enabled is the value in manager.json now (false when the key is absent: off unless set).
	Enabled bool `json:"enabled"`
	// Configured is whether the key is in the file at all: false means "never set", reads as off.
	Configured bool `json:"configured"`
	// Applied is whether a manager is connected to take the change; false applies when one connects.
	Applied bool `json:"applied"`
	// LastChange is the last recorded switch of it, when one was recorded.
	LastChange *FleetAutonomyChange `json:"last_change,omitempty"`
}

// FleetAutonomyChange is one recorded switch: who set what, from what, and when.
type FleetAutonomyChange = fleetAutonomyChange

type fleetAutonomyChange struct {
	At       time.Time `json:"at"`
	Enabled  bool      `json:"enabled"`
	Before   bool      `json:"before"`
	Actor    string    `json:"actor"`
	ActorDev string    `json:"device,omitempty"` // the device's own name, when it has one
	Result   string    `json:"result"`           // saved | refused | not_applied
}

// fleetAutonomyUpdateRequest is PUT's body: enabled is required and must be a boolean.
type fleetAutonomyUpdateRequest struct {
	Enabled *bool `json:"enabled"`
}

// FleetAutonomyDeps binds the switch route to the hub root's file, audit store and manager signal.
type FleetAutonomyDeps = fleetAutonomyDeps

type fleetAutonomyDeps struct {
	// OwnerDevice reports whether the principal is the owner's own signed-in full device.
	OwnerDevice func(r *http.Request) bool
	// Actor names who switched it for the audit record (credential id; empty id is the master token).
	Actor func(r *http.Request) (actor, deviceName string)
	// SwitchName is the dotted manager.json key used in log lines.
	SwitchName string
	// File returns the manager.json the hub may write, or an error when it runs elsewhere.
	File func() (string, error)
	// Read returns the switch value and whether the key is present in the file.
	Read func(file string) (enabled, configured bool, err error)
	// Write sets the key atomically, preserving every other key.
	Write func(file string, enabled bool) error
	// Clear removes the key again (the file did not have it before the change).
	Clear func(file string) error
	// LastChange returns the last recorded switch, when one exists.
	LastChange func(ctx context.Context) (*FleetAutonomyChange, error)
	// Record keeps one per-switch record and the last-change record.
	Record func(ctx context.Context, change FleetAutonomyChange) error
	// Applied reports whether the built-in manager is connected to take the change.
	Applied func() bool
	// Logf writes the settings audit log line.
	Logf func(format string, args ...any)
	// NotifyManager tells the manager to read its file again (manager.updated).
	NotifyManager func()
}

const (
	codeOwnerOnly             = "owner_only"
	codeFleetAutonomyNotLocal = "manager_not_local"
)

var errFleetAutonomyOwnerOnly = errors.New("only your own signed-in device may read or change this switch")

// RegisterFleetAutonomyRoutes mounts GET/PUT /api/v1/settings/fleet-autonomy on the protected app
// api mux, at the same point in registerAPIRoutes as the old h.fleetAutonomyRoutes registrar.
func RegisterFleetAutonomyRoutes(mux *http.ServeMux, d FleetAutonomyDeps) {
	mux.HandleFunc("GET /api/v1/settings/fleet-autonomy", func(w http.ResponseWriter, r *http.Request) {
		GetFleetAutonomy(w, r, d)
	})
	mux.HandleFunc("PUT /api/v1/settings/fleet-autonomy", func(w http.ResponseWriter, r *http.Request) {
		PutFleetAutonomy(w, r, d)
	})
}

// GetFleetAutonomy reads the switch for the owner's own signed-in device only.
func GetFleetAutonomy(w http.ResponseWriter, r *http.Request, d FleetAutonomyDeps) {
	if !d.OwnerDevice(r) {
		writeErrCode(w, http.StatusForbidden, codeOwnerOnly, errFleetAutonomyOwnerOnly)
		return
	}
	file, err := d.File()
	if err != nil {
		writeErrCode(w, http.StatusConflict, codeFleetAutonomyNotLocal, err)
		return
	}
	on, configured, err := d.Read(file)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	state := FleetAutonomyState{Enabled: on, Configured: configured, Applied: d.Applied()}
	if last, err := d.LastChange(r.Context()); err != nil {
		d.Logf("settings: read the last %s change: %v", d.SwitchName, err)
	} else {
		state.LastChange = last
	}
	writeJSON(w, state)
}

// PutFleetAutonomy records and applies one switch, undoing the file write if the audit record
// cannot be written, so no change is ever unrecorded.
func PutFleetAutonomy(w http.ResponseWriter, r *http.Request, d FleetAutonomyDeps) {
	if !d.OwnerDevice(r) {
		writeErrCode(w, http.StatusForbidden, codeOwnerOnly, errFleetAutonomyOwnerOnly)
		return
	}
	var body fleetAutonomyUpdateRequest
	if err := decodeJSONBody(w, r, &body, 1<<10); err != nil || body.Enabled == nil {
		writeBodyErr(w, err, errors.New("enabled is required"))
		return
	}
	file, err := d.File()
	if err != nil {
		writeErrCode(w, http.StatusConflict, codeFleetAutonomyNotLocal, err)
		return
	}
	on, configured, err := d.Read(file)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	actor, deviceName := d.Actor(r)
	change := FleetAutonomyChange{
		At:       time.Now().UTC(),
		Enabled:  *body.Enabled,
		Before:   on,
		Actor:    actor,
		ActorDev: deviceName,
		Result:   "saved",
	}
	if !configured || on != *body.Enabled {
		if err := d.Write(file, *body.Enabled); err != nil {
			d.Logf("settings: write %s: %v", d.SwitchName, err)
			change.Result = "not_applied"
			_ = d.Record(r.Context(), change)
			writeErr(w, http.StatusServiceUnavailable, errors.New("the setting could not be written"))
			return
		}
	}
	if err := d.Record(r.Context(), change); err != nil {
		if change.Result == "saved" {
			// No unrecorded change: the file goes back to exactly what it was (the key as it was, or absent).
			if configured {
				_ = d.Write(file, on)
			} else {
				_ = d.Clear(file)
			}
		}
		d.Logf("settings: record %s: %v", d.SwitchName, err)
		writeErr(w, http.StatusServiceUnavailable, errors.New("the change could not be recorded: nothing changed"))
		return
	}
	d.Logf("settings: %s = %v by %s (was %v)", d.SwitchName, *body.Enabled, change.Actor, on)
	d.NotifyManager() // the manager reads its file again (manager.updated)
	writeJSON(w, FleetAutonomyState{
		Enabled:    *body.Enabled,
		Configured: true,
		Applied:    d.Applied(),
		LastChange: &change,
	})
}
