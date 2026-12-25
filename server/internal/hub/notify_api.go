package hub

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/scriptnotify"
)

// POST /api/v1/notify lets extensions with the notify scope, full credentials and peer components alert the user's
// devices. The caller decides what deserves a nudge and the Hub handles delivery.

type notifyRequest = extwire.NotifyRequest

const (
	levelActive        = extwire.LevelActive
	levelTimeSensitive = extwire.LevelTimeSensitive
	notifyTitleMost    = extwire.NotifyTitleMost
	notifyBodyMost     = extwire.NotifyBodyMost
	notifyIDMost       = extwire.NotifyIDMost
	notifyRefMost      = extwire.NotifyRefMost
	// notifyPayloadMost keeps the whole push under APNs' 4 KB with room for hub_id; the relay shortens alerts
	// itself (sealFor), a direct push would be refused.
	notifyPayloadMost = push.NotifyPayloadMost
	// notifyCollapse keeps a caller's ids apart from the hub's own (interaction ids).
	notifyCollapse = "notify:"
	// extensionCollapse keeps an extension's (extensionNotifyIDs) apart from every other caller's.
	extensionCollapse = "notify-ext:"
	// kindAlert is the WebSocket notify event's kind for these (docs/protocol/protocol.md "Notifications over the persistent connection (ws_notify)").
	kindAlert = "alert"
)

func notifyPayload(r notifyRequest, machine, extID string) map[string]any {
	return pushburst.NotifyPayload(r, machine, extID)
}

// extensionOf is the extension a caller is, "" for any other credential.
func extensionOf(p principal) string {
	if p.Role == roleExtension {
		return p.Extension
	}
	return ""
}

// machineNameFor is the name shown under a notification that opens a session: its machine's.
func (h *Hub) machineNameFor(in notifyRequest) string {
	if in.SessionID == "" {
		return ""
	}
	return h.machineName(in.MachineID.String())
}

// extensionNotifyIDs are what an extension's notification with id goes out under: ws on the WebSocket, collapse on the
// push. The same id from the same extension of the same manager still replaces its earlier alert, but another
// extension's, another manager's or any other caller's does not: ws is longer than a caller's own id may be
// (notifyIDMost), and collapse is not under notifyCollapse.
func extensionNotifyIDs(manager, extension, id string) (ws, collapse string) {
	sum := sha256.New()
	sum.Write([]byte("notify\x00"))
	for _, s := range []string{manager, extension} {
		sum.Write(binary.AppendUvarint(nil, uint64(len(s))))
		sum.Write([]byte(s))
	}
	sum.Write([]byte(id))
	h := hex.EncodeToString(sum.Sum(nil))
	return "ext:" + h, extensionCollapse + h[:32]
}

// deliverNotify sends a validated notification to the devices that take them: the reply is {"sent":true} when a
// recipient is selected, {"sent":false,"held":true,"reason":...} when push grading holds it, or
// {"sent":false,"reason":"muted"|"no_device"|"filtered"}. An error is the caller's
// (a payload too large for APNs). machine is the subtitle:
// the machine's name, "" for none. manager is whose it is (an extension's manager, a computer's for its
// `personad notify` or for a request naming that computer): devices that turned that manager's pushes off skip it;
// "" (no extension and no computer of this hub named) is the hub's own, which no device mutes.
func (h *Hub) deliverNotify(in notifyRequest, machine, extID, manager string) (wire.NotifyResult, error) {
	return h.deliverNotifyLocalized(in, machine, extID, manager, nil)
}

func (h *Hub) deliverNotifyLocalized(in notifyRequest, machine, extID, manager string, localize scriptnotify.Localizer) (wire.NotifyResult, error) {
	// A switched-off alert category takes the same muted answer as a muted session: no payload build, push, WebSocket
	// event or intercept. categoryOff is set by the handler's alertCategory resolution (#13402).
	if in.CategoryOff || (in.SessionID != "" && h.muted(in.MachineID.String(), in.SessionID.String())) {
		return wire.NotifyResult{Reason: "muted"}, nil
	}
	defaultIn := scriptnotify.RenderFor(in, machine, h.userLang(), localize, fitBody)
	payload := notifyPayload(defaultIn, machine, extID)
	if raw, _ := json.Marshal(payload); len(raw) > notifyPayloadMost {
		return wire.NotifyResult{}, errors.New("notification is too large")
	}
	id, collapse := string(in.ID), ""
	switch {
	case id != "" && extID != "":
		id, collapse = extensionNotifyIDs(manager, extID, id)
	case id != "":
		collapse = notifyCollapse + id
	}
	// Something that needs you: devices that turned off "Needs you" (prefs.input) get none of these either.
	wants := pushWants{Kind: "input"}.fn()
	build := func(lang i18n.Lang) map[string]any {
		if localize == nil {
			return payload
		}
		return notifyPayload(scriptnotify.RenderFor(in, machine, lang, localize, fitBody), machine, extID)
	}
	extSubject := extID
	if extID != "" && in.Category != "" {
		extSubject = extID + ":" + in.Category
	}
	policy := pushPolicy{kind: kindAlert, level: in.PushLevel, machineID: in.MachineID.String(), sessionID: in.SessionID.String(), title: defaultIn.Title, body: defaultIn.Body, extension: extSubject}
	if in.ID != "" { // the caller's own id, apart from every other manager's and extension's same id
		policy.relatedKey = "notify:" + manager + "/" + extID + "/" + string(in.ID)
	}
	quiet := quietNone
	if in.Destination != nil || in.OccurrenceKey != "" {
		quiet, policy.link = quietHush, in.Link
	}
	pushSelected, pushReachable, heldReason, tracker, burstRes := h.push.sendFromPolicyTracked(manager, policy, build, collapse, wants, quiet, nil, nil, true, h.pushZeroAccepted)
	if heldReason != "" {
		return wire.NotifyResult{Held: true, Reason: heldReason}, nil
	}
	ws := build
	if id != "" {
		// The WebSocket event carries the id itself (not the push), so an Android phone replaces the earlier alert too.
		ws = func(lang i18n.Lang) map[string]any {
			withID := maps.Clone(build(lang))
			withID["id"] = id
			return withID
		}
	}
	wsr := h.notifyWSFrom(manager, kindAlert, ws, wants, quiet)
	tracker.setLiveDelivered(wsr.liveDelivered)
	h.push.settleBurst(burstRes, pushSelected+wsr.selected > 0)
	if reason := (pushOutcome{devices: pushSelected + wsr.selected, reachable: pushReachable + wsr.reachable}).reason(); reason != "" {
		return wire.NotifyResult{Reason: reason}, nil
	}
	return wire.NotifyResult{Sent: true}, nil
}

// scriptNotify is a node's `personad notify` (node/scriptcli.go), attributed to the machine's manager (machineOwner).
func (m *Machine) scriptNotify(params json.RawMessage) (any, error) {
	in, loc, err := scriptnotify.DecodeScript(params, m.cfg.ID, m.name(), fitBody)
	if err != nil {
		return nil, err
	}
	return m.hub.deliverNotifyLocalized(in, m.name(), "", m.hub.machineOwner(m.cfg.ID), loc)
}

func fitBody(in notifyRequest, machine string) string {
	return scriptnotify.FitBody(in, machine, notifyPayloadMost, notifyPayload)
}

type notifyOccurrenceStore interface {
	AcceptNotifyOccurrence(context.Context, string, string, wire.NotifyOccurrenceKey) (bool, error)
}

// notifyDeps binds the moved POST /api/v1/notify handler to the Hub root's delivery, category and ownership
// adapters. Registration, decoding, validation, typed request/response shapes and error mapping live in hub/push.
func (h *Hub) notifyDeps() push.NotifyDeps {
	return push.NotifyDeps{
		Principal: func(r *http.Request) push.NotifyPrincipal {
			p := principalOf(r.Context())
			return push.NotifyPrincipal{
				Extension:    p.Role == roleExtension,
				Component:    p.Role == bus.RoleComponent,
				ExtensionID:  extensionOf(p),
				Manager:      p.Manager,
				Installation: p.notifyInstallation,
			}
		},
		AlertCategory:   h.alertCategory,
		CategoryMessage: categoryCodeMessage,
		OwnsRef:         h.ownsRef,
		RejectOtherManager: func(w http.ResponseWriter) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		},
		MachineExists: func(id string) bool { return h.machineByID(id) != nil },
		MachineOwner:  h.machineOwner,
		MachineName:   h.machineNameFor,
		OccurrenceStoreAvailable: func() bool {
			_, ok := h.store.(notifyOccurrenceStore)
			return ok
		},
		AcceptOccurrence: func(ctx context.Context, manager, installation string, key wire.NotifyOccurrenceKey) (bool, error) {
			store, _ := h.store.(notifyOccurrenceStore)
			return store.AcceptNotifyOccurrence(ctx, manager, installation, key)
		},
		Deliver: h.deliverNotify,
	}
}

// notifyRoutes is the thin root bridge used by production registration and the root's white-box tests.
func (h *Hub) notifyRoutes(api *http.ServeMux) {
	push.RegisterNotifyRoutes(api, h.notifyDeps())
}
