package httpauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Browser sign-in (#6862, #10291; docs/protocol/protocol.md "Browser QR sign-in"): a browser on the sign-in page asks
// for a code, a signed-in full device scans it and allows it, the device then shows a two-digit number, and the
// browser must type that number before it gets its own web credential. A wrong number voids the request: someone who
// sends a code to the owner would need the owner to read the number back to them.
//
// Requests are short-lived handshakes kept in memory, like the password login flows. Durable device credentials are
// issued only after the number matches, and are stored in Postgres.

// Browser state values. States: pending → scanned (a device looked) → confirm (a device allowed; waiting for the
// browser's number) → approved (the number matched). denied (the device said no) and voided (a wrong number) end a
// request.
const (
	browserPending  = "pending"
	browserScanned  = "scanned"
	browserConfirm  = "confirm"
	browserApproved = "approved"
	browserDenied   = "denied"
	browserVoided   = "voided"
)

// BrowserFlow is one in-memory browser QR handshake. Every field is exported because the root state map stores
// these records and root white-box tests read ExpiresAt/Token directly.
type BrowserFlow = browserFlow

type browserFlow struct {
	Source       string
	Masked       string // the source as auth logs write it (maskedSource)
	Network      string // browserNetwork: what the approving device is told
	CreatedAt    time.Time
	Issued       bool
	Secret       string
	Name         string
	State        string
	ApproverHash string
	Token        string
	DeviceID     string
	Number       string // shown on the approving device, typed in the browser
	Replaces     string // this browser's previous web credential, as in POST /auth/tokens
	Replaced     string
	Until        time.Time
}

// QRImage is the JSON QR matrix returned by the start route; it mirrors the root qrImage wire shape.
type QRImage = qrImage

type qrImage struct {
	Size int      `json:"size"`
	Rows []string `json:"rows"`
}

// BrowserStore is the persistence slice the browser routes use.
type BrowserStore = browserStore

type browserStore interface {
	DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error)
	CreateDeviceToken(ctx context.Context, t db.DeviceToken, hash string) error
}

// BrowserApprover is the authenticated device allowed to approve a handshake. The exported alias to an
// unexported record is the route-package ratchet shape (it is a port DTO, not an exported domain record).
type BrowserApprover = browserApprover

type browserApprover struct {
	ID      string
	Name    string
	Allowed bool
}

// BrowserDeps binds the /api/v1/auth/browser-login* routes to the Hub state and lifecycle.
type BrowserDeps = browserDeps

type browserDeps struct {
	Store func() BrowserStore

	// Limited applies browser sign-in's own rate budgets and writes the 429 envelope.
	Limited func(w http.ResponseWriter, r *http.Request, start bool) bool

	// Lock/Unlock guard the root handshake map; Flows returns that same map.
	Lock   func()
	Unlock func()
	Flows  func() map[string]*BrowserFlow
	// Miss charges an unknown id/secret poll or confirm against the per-source miss budget.
	Miss func(r *http.Request)

	RandomToken func() string
	RandomHex   func(n int) string
	HashToken   func(string) string

	HubID func() string
	Logf  func(format string, args ...any)

	// Forwarded reports whether the request arrived through the mesh forward context.
	Forwarded func(r *http.Request) bool

	// Request metadata and network classification.
	SourceIP     func(r *http.Request) string
	MaskedSource func(r *http.Request) string
	Network      func(r *http.Request) string
	NewQR        func(link string) (QRImage, error)
	Approver     func(r *http.Request) BrowserApprover
	Auth         func(next http.Handler) http.Handler

	// Credential issuance side effects.
	AutoEnroll    func(ctx context.Context, deviceID string, approver *db.DeviceToken)
	ReplaceToken  func(ctx context.Context, newID, kind, old string) string
	NotifyPairing func(name, id string)

	// Write/lifecycle gates for the outer wrapper and prefix.
	IsWrite       func(r *http.Request) bool
	DRQuarantined func() bool
	DRErrorCode   func() string
	QuiesceBegin  func() bool
	QuiesceEnd    func()

	MemberForward func(http.Handler) http.Handler
	Gate          func(http.Handler) http.Handler
}

type browserRoutes struct {
	d browserDeps
}

// browserStartResponse is POST /browser-login/start. Fields are alphabetical to match the old sorted map.
type browserStartResponse struct {
	ExpiresAt time.Time `json:"expires_at"`
	ID        string    `json:"id"`
	QR        QRImage   `json:"qr"`
	Secret    string    `json:"secret"`
	URL       string    `json:"url"`
}

type browserStateResponse struct {
	State string `json:"state"`
}

type browserIssueResponse struct {
	ID       string `json:"id"`
	Replaced string `json:"replaced,omitempty"`
	State    string `json:"state"`
	Token    string `json:"token"`
}

type browserApproveResponse struct {
	AgeSeconds int       `json:"age_seconds"`
	ExpiresAt  time.Time `json:"expires_at"`
	Name       string    `json:"name"`
	Network    string    `json:"network"`
	Number     string    `json:"number,omitempty"`
	Source     string    `json:"source"`
	State      string    `json:"state"`
}

// browserNumber is a fresh two-digit number, 10–99.
func browserNumber() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(90))
	if err != nil {
		return "", err
	}
	return fmt.Sprint(10 + n.Int64()), nil
}

// requestToken is the credential a request authenticated with, as auth reads it.
func requestToken(r *http.Request) string {
	if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); tok != "" {
		return tok
	}
	return r.URL.Query().Get("token")
}

// browserConflict answers 409 with the request's state, so the browser can show where it ended.
func browserConflict(w http.ResponseWriter, code string, err error, state string) {
	body := apierr.LocalizedBody(http.StatusConflict, code, err, i18n.OfWriter(w))
	body["state"] = state
	writeErrorBody(w, http.StatusConflict, body)
}

// NewBrowserLoginHandler builds the browser login handler: the four exact routes (approve behind the
// root auth chain) plus the transport/write/DR/quiesce/store wrapper. It is reused by the mesh center
// sign-in dispatcher.
func NewBrowserLoginHandler(d BrowserDeps) http.Handler {
	b := &browserRoutes{d: d}
	routes := http.NewServeMux()
	routes.HandleFunc("POST /api/v1/auth/browser-login/start", b.start)
	routes.HandleFunc("POST /api/v1/auth/browser-login/poll", b.poll)
	routes.HandleFunc("POST /api/v1/auth/browser-login/confirm", b.confirm)
	approval := http.HandlerFunc(b.approve)
	routes.Handle("POST /api/v1/auth/browser-login/approve", d.Auth(approval))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		forwarded := d.Forwarded(r)
		if code, err := BrowserLoginWriteCheck(r, forwarded); err != nil {
			d.Logf("%s", BrowserRefusal(r, BrowserWriteReason(err)))
			writeErrCode(w, http.StatusForbidden, code, err)
			return
		}
		// Approving a sign-in writes a device token in the hub's database: refuse
		// writes while the hub is in DR quarantine safe mode or paused for a snapshot.
		if d.IsWrite(r) {
			if d.DRQuarantined() {
				writeErrCode(w, http.StatusServiceUnavailable, d.DRErrorCode(), errors.New("hub is in disaster-recovery quarantine safe mode"))
				return
			}
			if !d.QuiesceBegin() {
				writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-selfupdate.err_quiesced"))
				return
			}
			defer d.QuiesceEnd()
		}
		if d.Store() == nil {
			writeErrCode(w, http.StatusServiceUnavailable, "unavailable", i18n.Err("hub-browser_login.unavailable"))
			return
		}
		routes.ServeHTTP(w, r)
	})
}

// RegisterBrowserPrefix mounts the /api/v1/auth/browser-login/ prefix under the root gate with the
// outer same-origin check and member forwarding.
func RegisterBrowserPrefix(mux *http.ServeMux, d BrowserDeps, handler http.Handler) {
	// Transport as link sign-in has it (gate): plaintext is refused only from the internet, so a hub on plain LAN HTTP
	// and one behind an HTTPS proxy both work. The credential this hands out is the same kind POST /auth/tokens does.
	// On a member hub, transport and same-origin checks finish at ingress before forwarding to the primary hub over
	// the mesh link so browsers and phones sign in to the same owner through entry hubs.
	forward := d.MemberForward(handler)
	mux.Handle("/api/v1/auth/browser-login/", d.Gate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code, err := BrowserLoginWriteCheck(r, false); err != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			d.Logf("%s", BrowserRefusal(r, BrowserWriteReason(err)))
			writeErrCode(w, http.StatusForbidden, code, err)
			return
		}
		forward.ServeHTTP(w, r)
	})))
}

func (b *browserRoutes) start(w http.ResponseWriter, r *http.Request) {
	if b.d.Limited(w, r, true) {
		return
	}
	var in struct {
		Name     string `json:"name"`
		Replaces string `json:"replaces,omitempty"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	in.Name, in.Replaces = strings.TrimSpace(in.Name), strings.TrimSpace(in.Replaces)
	if in.Name == "" || len([]rune(in.Name)) > 80 || strings.IndexFunc(in.Name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		writeErrCode(w, http.StatusBadRequest, "bad_request", i18n.Err("hub-browser_login.invalid_name"))
		return
	}
	if len(in.Replaces) > 64 {
		writeErrCode(w, http.StatusBadRequest, "bad_request", i18n.Err("hub-browser_login.invalid_replaces"))
		return
	}
	b.d.Lock()
	defer b.d.Unlock()
	flows := b.d.Flows()
	for id, f := range flows {
		if !time.Now().Before(f.Until) {
			delete(flows, id)
		}
	}
	if len(flows) >= PasswordFlowLimit {
		writeErrCode(w, http.StatusTooManyRequests, "busy", i18n.Err("hub-browser_login.busy"))
		return
	}
	id, secret := b.d.RandomToken(), b.d.RandomToken()
	f := &BrowserFlow{Secret: b.d.HashToken(secret), Name: in.Name, Source: b.d.SourceIP(r), Masked: b.d.MaskedSource(r), Network: b.d.Network(r),
		Replaces: in.Replaces, CreatedAt: time.Now(), State: browserPending, Until: time.Now().Add(PasswordFlowLifetime)}
	link := "persona://browser-login?" + url.Values{"hub": {b.d.HubID()}, "request": {id}}.Encode()
	qr, err := b.d.NewQR(link)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	flows[id] = f
	writeJSON(w, browserStartResponse{ExpiresAt: f.Until, ID: id, QR: qr, Secret: secret, URL: link})
}

func (b *browserRoutes) poll(w http.ResponseWriter, r *http.Request) {
	if b.d.Limited(w, r, false) {
		return
	}
	var in struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	b.d.Lock()
	defer b.d.Unlock()
	f := b.flow(w, r, in.ID, in.Secret)
	if f == nil {
		return
	}
	if f.State != browserApproved {
		writeJSON(w, browserStateResponse{State: f.State})
		return
	}
	b.issue(w, r, f)
}

// The browser types the number the approving device shows. One try: a wrong number voids the request.
func (b *browserRoutes) confirm(w http.ResponseWriter, r *http.Request) {
	if b.d.Limited(w, r, false) {
		return
	}
	var in struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
		Number string `json:"number"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	b.d.Lock()
	defer b.d.Unlock()
	f := b.flow(w, r, in.ID, in.Secret)
	if f == nil {
		return
	}
	if f.State != browserConfirm && f.State != browserApproved {
		browserConflict(w, "not_waiting", i18n.Err("hub-browser_login.not_waiting"), f.State)
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(in.Number)), []byte(f.Number)) != 1 {
		if f.State == browserConfirm {
			f.State = browserVoided
			b.d.Logf("browser sign-in for %q (requested from %s) voided: the number typed did not match", f.Name, f.Masked)
		}
		browserConflict(w, "number_mismatch", i18n.Err("hub-browser_login.number_mismatch"), f.State)
		return
	}
	f.State = browserApproved
	b.issue(w, r, f)
}

func (b *browserRoutes) approve(w http.ResponseWriter, r *http.Request) {
	who := b.d.Approver(r)
	if !who.Allowed || who.ID == "" {
		b.d.Logf("%s", BrowserRefusal(r, "device_required"))
		writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-browser_login.device_required"))
		return
	}
	var in struct {
		ID    string `json:"id"`
		Hub   string `json:"hub"`
		Allow *bool  `json:"allow,omitempty"`
		// The device will show the number (browser_qr_match). An app from before it would close and leave the
		// browser waiting for a number nobody saw, so its Allow is refused with update_required.
		ShowNumber bool `json:"show_number,omitempty"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	if in.Hub != b.d.HubID() {
		writeErrCode(w, http.StatusBadRequest, "other_hub", i18n.Err("hub-browser_login.other_hub"))
		return
	}
	b.d.Lock()
	defer b.d.Unlock()
	flows := b.d.Flows()
	f := flows[in.ID]
	if f == nil || !time.Now().Before(f.Until) {
		writeErrCode(w, http.StatusGone, "expired", i18n.Err("hub-browser_login.expired"))
		return
	}
	caller := b.d.HashToken(requestToken(r))
	switch {
	case in.Allow == nil:
		if f.State == browserPending {
			f.State = browserScanned
		}
	case *in.Allow && !in.ShowNumber:
		writeErrCode(w, http.StatusBadRequest, "update_required", i18n.Err("hub-browser_login.update_required"))
		return
	case *in.Allow:
		if f.State != browserPending && f.State != browserScanned {
			writeErrCode(w, http.StatusConflict, "decided", i18n.Err("hub-browser_login.decided"))
			return
		}
		number, err := browserNumber()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		f.State, f.Number, f.ApproverHash = browserConfirm, number, caller
		b.d.Logf("browser sign-in for %q (requested from %s, %s) allowed by device %s %q; waiting for the browser's number", f.Name, f.Masked, f.Network, who.ID, who.Name)
	default:
		// The device that allowed it can still cancel while the browser hasn't typed the number.
		if f.State != browserPending && f.State != browserScanned && f.State != browserConfirm {
			writeErrCode(w, http.StatusConflict, "decided", i18n.Err("hub-browser_login.decided"))
			return
		}
		f.State = browserDenied
		b.d.Logf("browser sign-in for %q (requested from %s, %s) denied by device %s %q", f.Name, f.Masked, f.Network, who.ID, who.Name)
	}
	resp := browserApproveResponse{Name: f.Name, State: f.State, ExpiresAt: f.Until, Source: f.Source, Network: f.Network,
		AgeSeconds: int(time.Since(f.CreatedAt).Seconds())}
	// Only the device that allowed it sees the number, again if it asks again (its app was closed meanwhile).
	if f.State == browserConfirm && caller == f.ApproverHash {
		resp.Number = f.Number
	}
	writeJSON(w, resp)
}

// flow finds the browser's own request (its id and secret). Anything else counts as a miss and answers 410.
func (b *browserRoutes) flow(w http.ResponseWriter, r *http.Request, id, secret string) *BrowserFlow {
	f := b.d.Flows()[id]
	if f == nil || !time.Now().Before(f.Until) || subtle.ConstantTimeCompare([]byte(f.Secret), []byte(b.d.HashToken(secret))) != 1 {
		b.d.Miss(r)
		writeErrCode(w, http.StatusGone, "expired", i18n.Err("hub-browser_login.expired"))
		return nil
	}
	return f
}

// issue answers an approved request with its credential, creating it the first time. The same browser can
// retry a lost response without creating another device. Called with the handshake mutex held.
func (b *browserRoutes) issue(w http.ResponseWriter, r *http.Request, f *BrowserFlow) {
	store := b.d.Store()
	approver, err := store.DeviceTokenByHash(r.Context(), f.ApproverHash)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if approver == nil || approver.Role != tokenRoleFull {
		b.d.Logf("%s", BrowserRefusal(r, "approver_revoked"))
		writeErrCode(w, http.StatusForbidden, "approver_revoked", i18n.Err("hub-browser_login.approver_revoked"))
		return
	}
	if f.Token == "" {
		f.Token, f.DeviceID = "jd_"+b.d.RandomHex(24), "dev_"+b.d.RandomHex(6)
	}
	if !f.Issued {
		// Reconcile a commit whose acknowledgement was lost using the same identity.
		existing, err := store.DeviceTokenByHash(r.Context(), b.d.HashToken(f.Token))
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		if existing == nil {
			if err := store.CreateDeviceToken(r.Context(), db.DeviceToken{ID: f.DeviceID, Name: f.Name, Kind: "web", Role: tokenRoleFull}, b.d.HashToken(f.Token)); err != nil {
				writeErr(w, http.StatusServiceUnavailable, err)
				return
			}
		}
		// Auto-enroll on single-owner hubs after 2-digit confirmation and before
		// replacing any prior web credential (so replacing approver's own token
		// still verifies the live approver, and unenrolled approvers never inherit
		// enrollment from f.Replaces).
		b.d.AutoEnroll(r.Context(), f.DeviceID, approver)
		f.Issued = true
		b.d.Logf("device token %s for %q (web, full) by browser sign-in, approved by device %s %q", f.DeviceID, f.Name, approver.ID, approver.Name)
		// Only a web credential, as in POST /auth/tokens: an id a browser kept cannot take a phone, a watch or a link off.
		if replaced := b.d.ReplaceToken(r.Context(), f.DeviceID, "web", f.Replaces); replaced != "" {
			f.Replaced = replaced
		}
		b.d.NotifyPairing(f.Name, f.DeviceID)
	}
	resp := browserIssueResponse{State: browserApproved, Token: f.Token, ID: f.DeviceID}
	if f.Replaced != "" {
		resp.Replaced = f.Replaced
	}
	writeJSON(w, resp)
}
