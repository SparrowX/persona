package httpauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bytemare/opaque"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/passwordpake"
)

// PasswordFlowLifetime bounds an unauthenticated PAKE handshake, and PasswordFlowLimit bounds the
// number of in-flight handshakes. They moved with the password/browser login routes (H12, #34788).
const (
	PasswordFlowLifetime = 5 * time.Minute // Protocol lifetime, not a latency claim.
	PasswordFlowLimit    = 128             // Bound unauthenticated state, not measured concurrency.
)

// PasswordStore is the persistence slice the password login routes use. The root Store satisfies it
// through a runtime assertion, exactly as the old root handler did.
type PasswordStore = passwordStore

type passwordStore interface {
	ClientPassword(context.Context) (*db.ClientPassword, error)
	SaveClientPassword(context.Context, db.ClientPassword, string, bool) (bool, []string, error)
	IssuePasswordDevice(context.Context, string, db.DeviceToken, string) (bool, error)
}

// PasswordFlow is one in-flight password PAKE handshake or admin registration. The root keeps the
// concrete state and adapts its private flow record to this port record.
type PasswordFlow = passwordFlow

type passwordFlow struct {
	Until        time.Time
	Registration *db.ClientPassword
	Admin        string
	Previous     string
	MAC          []byte
	Revision     string
	Name         string
	Kind         string
	Challenge    string
	Replaces     string
}

// PasswordDeps binds the /api/v1/auth/password/* and /api/v1/admin/password-login* routes to the
// Hub's state, store and lifecycle. Registration, parsing, validation, typed wire records and error
// mapping live here; every collaborator is a narrow function port the root supplies.
type PasswordDeps = passwordDeps

type passwordDeps struct {
	// Store returns the password-capable store per request. Nil means the database does not implement
	// the password store, and the handlers answer 503 unavailable exactly as passwordDB did.
	Store func() PasswordStore

	// Limited applies the password sign-in rate budgets and writes the 429 envelope.
	Limited func(w http.ResponseWriter, r *http.Request, count bool) bool

	// PutFlow / TakeFlow own the root handshake state; take always consumes the flow.
	PutFlow  func(PasswordFlow) (string, bool)
	TakeFlow func(id string) (PasswordFlow, bool)

	HubID   func() string
	HubName func() string

	RandomHex     func(n int) string
	RandomToken   func() string
	HashToken     func(string) string
	ReplaceToken  func(ctx context.Context, newID, kind, old string) string
	NotifyPairing func(name, id string)
	Revoked       func(id string)

	CurrentAdminSession func(r *http.Request) (*db.AdminSession, error)
	MemberRefuses       func(w http.ResponseWriter) bool

	// Transport and write gates for the unauthenticated open handler and its prefix.
	Forwarded        func(r *http.Request) bool
	PlainLinkAllowed func(r *http.Request) bool
	AdminWriteCheck  func(r *http.Request) (string, error)

	// DR quarantine safe mode and snapshot quiesce.
	DRQuarantined func() bool
	DRErrorCode   func() string
	QuiesceBegin  func() bool
	QuiesceEnd    func()

	// MemberForward transports the open handler to the primary hub on a member hub.
	MemberForward func(http.Handler) http.Handler
}

type passwordRoutes struct {
	d passwordDeps
}

// passwordStateResponse is GET /api/v1/auth/password/state.
type passwordStateResponse struct {
	Enabled  bool   `json:"enabled"`
	Suite    string `json:"suite"`
	HubID    string `json:"hub_id"`
	HubName  string `json:"hub_name"`
	Replaces bool   `json:"replaces"`
}

// passwordStartResponse is POST /api/v1/auth/password/start and register/start. Fields are ordered
// alphabetically so the typed record encodes byte-identically to the former sorted map.
type passwordStartResponse struct {
	Identity string `json:"identity"`
	Message  []byte `json:"message"`
	Session  string `json:"session"`
	Suite    string `json:"suite"`
}

type passwordCodeResponse struct {
	Code string `json:"code"`
}

// passwordDeviceResponse is the token issued by finish/exchange.
type passwordDeviceResponse struct {
	HubID    string `json:"hub_id"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Replaced string `json:"replaced,omitempty"`
	Token    string `json:"token"`
}

type adminPasswordStateResponse struct {
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	Revision   string `json:"revision"`
}

type adminPasswordSavedResponse struct {
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	Revision   string `json:"revision"`
}

// decodePasswordJSON decodes at most 8 KiB with unknown fields rejected and no trailing value,
// matching the root passwordJSON helper (which maps every decode failure to 400 bad_request).
func decodePasswordJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	d.DisallowUnknownFields() // In particular, never accept a plaintext password field.
	if err := d.Decode(v); err != nil {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_request"))
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_request"))
		return false
	}
	return true
}

func passwordInvalid(w http.ResponseWriter) {
	writeErrCode(w, http.StatusUnauthorized, "bad_password", i18n.Err("hub-password_login.invalid_proof"))
}

func (p *passwordRoutes) db(w http.ResponseWriter) (PasswordStore, bool) {
	s := p.d.Store()
	if s == nil {
		writeErrCode(w, http.StatusServiceUnavailable, "unavailable", i18n.Err("hub-password_login.unavailable"))
		return nil, false
	}
	return s, true
}

// NewPasswordLoginHandler builds the unauthenticated password login handler: the four exact routes
// behind the transport/write/DR/quiesce wrapper. It is mounted at the /api/v1/auth/password/ prefix
// and reused by the mesh center sign-in dispatcher.
func NewPasswordLoginHandler(d PasswordDeps) http.Handler {
	p := &passwordRoutes{d: d}
	open := http.NewServeMux()
	open.HandleFunc("GET /api/v1/auth/password/state", p.state)
	open.HandleFunc("POST /api/v1/auth/password/start", p.start)
	open.HandleFunc("POST /api/v1/auth/password/finish", p.finish)
	open.HandleFunc("POST /api/v1/auth/password/exchange", p.exchange)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		forwarded := p.d.Forwarded(r)
		if !forwarded && r.TLS == nil && !p.d.PlainLinkAllowed(r) {
			writeErrCode(w, 403, "tls_required", i18n.Err("hub-password_login.tls_required"))
			return
		}
		if r.Method != http.MethodGet {
			if forwarded {
				if code, err := ForwardedWriteCheck(r); err != nil {
					writeErrCode(w, 403, code, err)
					return
				}
			} else if code, err := p.d.AdminWriteCheck(r); err != nil {
				writeErrCode(w, 403, code, err)
				return
			}
			// Signing in writes a device token in the hub's database: refuse writes
			// while the hub is in DR quarantine safe mode or paused for a snapshot.
			if p.d.DRQuarantined() {
				writeErrCode(w, http.StatusServiceUnavailable, p.d.DRErrorCode(), errors.New("hub is in disaster-recovery quarantine safe mode"))
				return
			}
			if !p.d.QuiesceBegin() {
				writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-selfupdate.err_quiesced"))
				return
			}
			defer p.d.QuiesceEnd()
		}
		open.ServeHTTP(w, r)
	})
}

// RegisterPasswordPrefix mounts the /api/v1/auth/password/ prefix on the root mux with the outer
// transport/CSRF gate and member forwarding around the inner login handler.
func RegisterPasswordPrefix(mux *http.ServeMux, d PasswordDeps, handler http.Handler) {
	forward := d.MemberForward(handler)
	mux.Handle("/api/v1/auth/password/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Use the same proxy HTTPS policy as Persona Link; public forwarding headers are not trusted.
		if r.TLS == nil && !d.PlainLinkAllowed(r) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			writeErrCode(w, 403, "tls_required", i18n.Err("hub-password_login.tls_required"))
			return
		}
		if r.Method != http.MethodGet {
			if code, err := d.AdminWriteCheck(r); err != nil {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Referrer-Policy", "no-referrer")
				writeErrCode(w, 403, code, err)
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
}

// RegisterAdminPasswordRoutes mounts the five signed-in admin password-login routes on the closed
// admin mux. The admin auth/CSRF middleware already ran; each handler keeps the member refusal gate.
func RegisterAdminPasswordRoutes(mux *http.ServeMux, d PasswordDeps) {
	p := &passwordRoutes{d: d}
	mux.HandleFunc("GET /api/v1/admin/password-login", p.adminState)
	mux.HandleFunc("POST /api/v1/admin/password-login/register/start", p.adminRegisterStart)
	mux.HandleFunc("POST /api/v1/admin/password-login/register/finish", p.adminRegisterFinish)
	mux.HandleFunc("PUT /api/v1/admin/password-login", p.adminUpdate)
}

func (p *passwordRoutes) state(w http.ResponseWriter, r *http.Request) {
	s, ok := p.db(w)
	if !ok {
		return
	}
	pw, err := s.ClientPassword(r.Context())
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	writeJSON(w, passwordStateResponse{
		Enabled:  pw != nil && pw.Enabled,
		Suite:    passwordpake.Suite,
		HubID:    p.d.HubID(),
		HubName:  p.d.HubName(),
		Replaces: true,
	})
}

func (p *passwordRoutes) start(w http.ResponseWriter, r *http.Request) {
	if p.d.Limited(w, r, true) {
		return
	}
	var in struct {
		Message   []byte `json:"message"`
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Challenge string `json:"challenge"`
		Replaces  string `json:"replaces,omitempty"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	in.Replaces = strings.TrimSpace(in.Replaces)
	if in.Challenge != "" && !PKCEChallengePattern.MatchString(in.Challenge) {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_authorization"))
		return
	}
	if !ValidPasswordLoginKind(in.Kind) {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_kind"))
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if len([]rune(in.Name)) == 0 || len([]rune(in.Name)) > 80 {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_name"))
		return
	}
	s, ok := p.db(w)
	if !ok {
		return
	}
	pw, err := s.ClientPassword(r.Context())
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	if pw == nil || !pw.Enabled {
		writeErrCode(w, 403, "password_login_disabled", i18n.Err("hub-password_login.disabled"))
		return
	}
	server, err := passwordpake.Server(pw.ServerKeys)
	if err != nil {
		writeErr(w, 503, i18n.Err("hub-password_login.invalid_configuration"))
		return
	}
	ke1, err := server.Deserialize.KE1(in.Message)
	if err != nil {
		passwordInvalid(w)
		return
	}
	record, err := server.Deserialize.RegistrationRecord(pw.Record)
	if err != nil {
		writeErr(w, 503, i18n.Err("hub-password_login.invalid_configuration"))
		return
	}
	ke2, output, err := server.GenerateKE2(ke1, &opaque.ClientRecord{CredentialIdentifier: pw.CredentialID,
		ClientIdentity: passwordpake.ClientIdentity, RegistrationRecord: record})
	if err != nil {
		passwordInvalid(w)
		return
	}
	id, ok := p.d.PutFlow(passwordFlow{MAC: output.ClientMAC, Revision: pw.Revision, Name: in.Name, Kind: in.Kind, Challenge: in.Challenge, Replaces: in.Replaces})
	if !ok {
		writeErrCode(w, 503, "busy", i18n.Err("hub-password_login.busy"))
		return
	}
	writeJSON(w, passwordStartResponse{
		Identity: passwordpake.ServerIdentity(p.d.HubID()),
		Message:  ke2.Serialize(),
		Session:  id,
		Suite:    passwordpake.Suite,
	})
}

func (p *passwordRoutes) finish(w http.ResponseWriter, r *http.Request) {
	if p.d.Limited(w, r, false) {
		return
	}
	var in struct {
		Session string `json:"session"`
		Message []byte `json:"message"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	f, ok := p.d.TakeFlow(in.Session)
	if !ok || f.MAC == nil {
		passwordInvalid(w)
		return
	}
	server, _ := passwordpake.Configuration().Server()
	ke3, err := server.Deserialize.KE3(in.Message)
	if err != nil || server.LoginFinish(ke3, f.MAC) != nil {
		passwordInvalid(w)
		return
	}
	if f.Challenge != "" {
		f.MAC = nil
		code, ok := p.d.PutFlow(f)
		if !ok {
			writeErrCode(w, 503, "busy", i18n.Err("hub-password_login.retry"))
			return
		}
		writeJSON(w, passwordCodeResponse{Code: code})
		return
	}
	p.issueDevice(w, r, f)
}

func (p *passwordRoutes) exchange(w http.ResponseWriter, r *http.Request) {
	if p.d.Limited(w, r, false) {
		return
	}
	var in struct {
		Code     string `json:"code"`
		Verifier string `json:"verifier"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	f, ok := p.d.TakeFlow(in.Code)
	challenge := PKCEChallenge(in.Verifier)
	if !ok || f.MAC != nil || f.Challenge == "" || !PKCEVerifierPattern.MatchString(in.Verifier) || subtle.ConstantTimeCompare([]byte(f.Challenge), []byte(challenge)) != 1 {
		passwordInvalid(w)
		return
	}
	p.issueDevice(w, r, f)
}

func (p *passwordRoutes) issueDevice(w http.ResponseWriter, r *http.Request, f PasswordFlow) {
	s, ok := p.db(w)
	if !ok {
		return
	}
	kind := f.Kind
	if kind == "desktop" {
		kind = "other"
	}
	d := db.DeviceToken{ID: "dev_" + p.d.RandomHex(6), Name: f.Name, Kind: kind, Role: tokenRoleFull}
	token := "jd_" + p.d.RandomHex(24)
	issued, err := s.IssuePasswordDevice(r.Context(), f.Revision, d, p.d.HashToken(token))
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	if !issued {
		passwordInvalid(w)
		return
	}
	replaced := p.d.ReplaceToken(r.Context(), d.ID, kind, f.Replaces)
	p.d.NotifyPairing(d.Name, d.ID)
	resp := passwordDeviceResponse{HubID: p.d.HubID(), ID: d.ID, Name: d.Name, Token: token}
	if replaced != "" {
		resp.Replaced = replaced
	}
	writeJSON(w, resp)
}

func (p *passwordRoutes) adminState(w http.ResponseWriter, r *http.Request) {
	if p.d.MemberRefuses(w) {
		return
	}
	s, ok := p.db(w)
	if !ok {
		return
	}
	pw, err := s.ClientPassword(r.Context())
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	writeJSON(w, adminPasswordStateResponse{Enabled: pw != nil && pw.Enabled, Configured: pw != nil, Revision: PasswordRevision(pw)})
}

func (p *passwordRoutes) adminRegisterStart(w http.ResponseWriter, r *http.Request) {
	if p.d.MemberRefuses(w) {
		return
	}
	var in struct {
		Message  []byte `json:"message"`
		Revision string `json:"revision"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	server, keys, err := passwordpake.NewServer(p.d.HubID())
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	request, err := server.Deserialize.RegistrationRequest(in.Message)
	if err != nil {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_registration_message"))
		return
	}
	credential := opaque.RandomBytes(64)
	response, err := server.RegistrationResponse(request, credential, nil)
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	session, _ := p.d.CurrentAdminSession(r)
	if session == nil {
		writeErrCode(w, 401, "login_required", i18n.Err("hub-password_login.login_required"))
		return
	}
	id, ok := p.d.PutFlow(passwordFlow{Admin: session.IDHash, Previous: in.Revision,
		Registration: &db.ClientPassword{Enabled: true, Revision: p.d.RandomToken(), ServerKeys: keys, CredentialID: credential}})
	if !ok {
		writeErrCode(w, 503, "busy", i18n.Err("hub-password_login.settings_busy"))
		return
	}
	writeJSON(w, passwordStartResponse{
		Identity: passwordpake.ServerIdentity(p.d.HubID()),
		Message:  response.Serialize(),
		Session:  id,
		Suite:    passwordpake.Suite,
	})
}

func (p *passwordRoutes) adminRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if p.d.MemberRefuses(w) {
		return
	}
	var in struct {
		Session string `json:"session"`
		Message []byte `json:"message"`
		Revoke  bool   `json:"revoke_devices"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	f, ok := p.d.TakeFlow(in.Session)
	session, _ := p.d.CurrentAdminSession(r)
	if !ok || f.Registration == nil || session == nil || f.Admin != session.IDHash {
		writeErrCode(w, 400, "invalid_registration", i18n.Err("hub-password_login.expired_settings"))
		return
	}
	server, _ := passwordpake.Configuration().Server()
	if _, err := server.Deserialize.RegistrationRecord(in.Message); err != nil {
		writeErrCode(w, 400, "bad_request", i18n.Err("hub-password_login.invalid_record"))
		return
	}
	f.Registration.Record = in.Message
	p.savePassword(w, r, *f.Registration, f.Previous, in.Revoke)
}

func (p *passwordRoutes) adminUpdate(w http.ResponseWriter, r *http.Request) {
	if p.d.MemberRefuses(w) {
		return
	}
	var in struct {
		Enabled  bool   `json:"enabled"`
		Revision string `json:"revision"`
		Revoke   bool   `json:"revoke_devices"`
	}
	if !decodePasswordJSON(w, r, &in) {
		return
	}
	s, ok := p.db(w)
	if !ok {
		return
	}
	pw, err := s.ClientPassword(r.Context())
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	if pw == nil {
		writeErrCode(w, 409, "not_set", i18n.Err("hub-password_login.not_set"))
		return
	}
	pw.Enabled, pw.Revision = in.Enabled, p.d.RandomToken()
	p.savePassword(w, r, *pw, in.Revision, in.Revoke)
}

func (p *passwordRoutes) savePassword(w http.ResponseWriter, r *http.Request, pw db.ClientPassword, previous string, revoke bool) {
	s, ok := p.db(w)
	if !ok {
		return
	}
	saved, ids, err := s.SaveClientPassword(r.Context(), pw, previous, revoke)
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	if !saved {
		writeErrCode(w, 409, "stale_settings", i18n.Err("hub-password_login.stale_settings"))
		return
	}
	for _, id := range ids {
		p.d.Revoked(id)
	}
	writeJSON(w, adminPasswordSavedResponse{Enabled: pw.Enabled, Configured: true, Revision: pw.Revision})
}
