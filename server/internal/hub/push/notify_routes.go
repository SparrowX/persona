package push

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// NotifyPayloadMost keeps the whole push under APNs' 4 KB with room for hub_id; the relay shortens alerts itself
// (sealFor), a direct push would be refused. The Hub root keeps an alias for its delivery core and white-box tests.
const NotifyPayloadMost = 3500

// NotifyPrincipal is the authenticated identity facts POST /api/v1/notify needs. Extension and Component are mutually
// exclusive for the roles the route accepts.
type NotifyPrincipal = notifyPrincipal

type notifyPrincipal struct {
	Extension bool
	Component bool
	// ExtensionID is the extension id for an extension credential, empty for every other role.
	ExtensionID string
	// Manager is the extension token's own manager, and empty for every other credential.
	Manager string
	// Installation is the extension installation id that owns occurrence receipts.
	Installation string
}

// NotifyDeps binds POST /api/v1/notify to the Hub root's category, ownership, machine and delivery adapters.
type NotifyDeps = notifyDeps

type notifyDeps struct {
	Principal func(*http.Request) NotifyPrincipal

	// AlertCategory resolves an extension category against the extension's manager report.
	AlertCategory func(manager, extension, category string) (priority string, off bool, code string)
	// CategoryMessage is the stable English sentence for a category refusal code.
	CategoryMessage func(code string) string
	// OwnsRef reports whether the manager owns the request's machine/session.
	OwnsRef func(manager, machine, session string) bool
	// RejectOtherManager writes the other_manager refusal.
	RejectOtherManager func(http.ResponseWriter)

	MachineExists func(machineID string) bool
	MachineOwner  func(machineID string) string
	MachineName   func(in extwire.NotifyRequest) string

	// OccurrenceStoreAvailable reports whether the configured store accepts occurrence receipts.
	OccurrenceStoreAvailable func() bool
	AcceptOccurrence         func(ctx context.Context, manager, installation string, key wire.NotifyOccurrenceKey) (bool, error)

	// Deliver runs the notification through the root's push and WebSocket delivery core.
	Deliver func(in extwire.NotifyRequest, machine, extID, manager string) (wire.NotifyResult, error)
}

// RegisterNotifyRoutes mounts POST /api/v1/notify.
func RegisterNotifyRoutes(api *http.ServeMux, d NotifyDeps) {
	api.HandleFunc("POST /api/v1/notify", func(w http.ResponseWriter, r *http.Request) {
		p := d.Principal(r)
		var in extwire.NotifyRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if p.Extension {
			decoder.DisallowUnknownFields()
		}
		if err := decoder.Decode(&in); err != nil {
			writeBodyErr(w, err)
			return
		}
		if (in.Destination != nil || in.OccurrenceKey != "" || extwire.HasQuickActions(in.Actions)) &&
			(!p.Extension || p.Installation == "") {
			writeErr(w, http.StatusForbidden, errors.New("requires an installed extension with explicit notify permission"))
			return
		}
		if p.Component {
			// Only the component alert fields contribute to the notification. In particular a component
			// cannot target a session or replace an alert sent by another credential.
			in = extwire.NotifyRequest{Title: in.Title, Body: in.Body, Route: in.Route}
		}
		// Whether the caller named push_level before validate() fills its P1 default: a category's priority is the
		// default only when the request did not name a level (#13402 design 6.4 case 6).
		explicitLevel := in.PushLevel != ""
		if !p.Extension && in.Category != "" {
			writeErr(w, http.StatusBadRequest, errors.New("category is only accepted for extension callers"))
			return
		}
		if !p.Extension && (len(in.Actions) > 0 || in.UI != "" || in.State != "") {
			writeErr(w, http.StatusBadRequest, errors.New("actions, ui and state are only accepted for extension callers"))
			return
		}
		if err := in.Validate(); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if p.Extension {
			// Resolve the category against this extension's own manager report (the token pins p.Manager): the two
			// 400 codes, the muted flag and the category's default priority (notify_categories.go).
			priority, off, code := d.AlertCategory(p.Manager, p.ExtensionID, in.Category)
			if code != "" {
				writeErrCode(w, http.StatusBadRequest, code, errors.New(d.CategoryMessage(code)))
				return
			}
			in.CategoryOff = off
			if !explicitLevel && priority != "" {
				in.PushLevel = priority
			}
		}
		// An extension's notification names only its own manager's machine and session (ownership.go ownsRef).
		if p.Extension && p.Manager != "" && !d.OwnsRef(p.Manager, in.MachineID.String(), in.SessionID.String()) {
			d.RejectOtherManager(w)
			return
		}
		// Whose it is, for the devices that muted a manager: an extension's is its manager's; any other credential's that
		// names a computer of this hub is that computer's manager's, as `personad notify` there (scriptNotify); else
		// (no machine, or an id this hub has no computer for) the hub's own, as before.
		manager := ""
		switch {
		case p.Extension:
			manager = p.Manager
		case d.MachineExists(in.MachineID.String()):
			manager = d.MachineOwner(in.MachineID.String())
		}
		machine := d.MachineName(in)
		if in.OccurrenceKey != "" {
			if raw, _ := json.Marshal(pushburst.NotifyPayload(in, machine, p.ExtensionID)); len(raw) > NotifyPayloadMost {
				writeErr(w, http.StatusBadRequest, errors.New("notification is too large"))
				return
			}
			if !d.OccurrenceStoreAvailable() {
				writeErr(w, http.StatusServiceUnavailable, errors.New("notification receipts unavailable"))
				return
			}
			accepted, err := d.AcceptOccurrence(r.Context(), manager, p.Installation, in.OccurrenceKey)
			if err != nil {
				writeErr(w, http.StatusServiceUnavailable, errors.New("notification acceptance failed"))
				return
			}
			if !accepted {
				apierr.WriteJSON(w, wire.NotifyResult{Duplicate: true, Reason: "already_accepted"})
				return
			}
		}
		res, err := d.Deliver(in, machine, p.ExtensionID, manager)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, res)
	})
}
