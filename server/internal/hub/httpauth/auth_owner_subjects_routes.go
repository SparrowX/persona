package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerSubjectStore is the owner-subject persistence slice the seven admin routes use. The root
// Store satisfies it through a runtime assertion, exactly as the old root handler did.
type OwnerSubjectStore interface {
	OwnerSubjects(context.Context, string) ([]db.OwnerSubject, error)
	CreateOwnerSubject(context.Context, string, string, string, string) (db.OwnerSubject, error)
	OwnerBinding(context.Context, string, string) (db.OwnerBinding, error)
	EnrollOwner(context.Context, string, string, string, string, string, int64) (db.OwnerBinding, error)
	WithdrawOwner(context.Context, string, string, string, string, int64) (db.OwnerBinding, error)
}

// OwnerRenameStore renames an owner subject's label.
type OwnerRenameStore interface {
	RenameOwnerSubject(context.Context, string, string, string, string, string, int64) (db.OwnerSubject, error)
}

// OwnerEnrollmentAuditStore reads owner enrollment audit rows for the overview.
type OwnerEnrollmentAuditStore interface {
	OwnerEnrollmentAudits(context.Context, string) ([]db.OwnerEnrollmentAudit, error)
}

// OwnerManager is the admin overview manager row. It mirrors the publicshare.AdminOwnerManager wire
// shape; the root adapter maps that type across the package boundary so httpauth never imports
// publicshare (which already imports httpauth). It is an exported alias to an unexported record,
// the route-package ratchet shape.
type OwnerManager = ownerManager

type ownerManager struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Online          bool       `json:"online"`
	SharingCapable  bool       `json:"sharing_capable"`
	OwnerSubject    *string    `json:"owner_subject"`
	OwnerLabel      string     `json:"owner_label,omitempty"`
	BindingRevision int64      `json:"binding_revision"`
	BoundAt         *time.Time `json:"bound_at,omitempty"`
	AutoBound       bool       `json:"auto_bound,omitempty"`
}

// OwnerInventorySession is the subset of a manager inventory ownership row the overview renders.
type OwnerInventorySession = ownerInventorySession

type ownerInventorySession struct {
	MachineID               string     `json:"machine_id"`
	SessionID               string     `json:"session_id"`
	Title                   string     `json:"title"`
	UpdatedAt               *time.Time `json:"updated_at,omitempty"`
	OwnerSubject            *string    `json:"owner_subject"`
	OwnerRevision           int64      `json:"owner_revision"`
	AttributedAt            *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind    string     `json:"attribution_actor_kind,omitempty"`
	AttributionCredentialID string     `json:"attribution_credential_id,omitempty"`
}

// OwnerInventoryAudit is a session attribution audit row the overview renders.
type OwnerInventoryAudit = ownerInventoryAudit

type ownerInventoryAudit struct {
	AuditID         string    `json:"audit_id"`
	MachineID       string    `json:"machine_id"`
	SessionID       string    `json:"session_id"`
	SessionTitle    string    `json:"session_title,omitempty"`
	OwnerSubject    string    `json:"owner_subject"`
	ActorKind       string    `json:"actor_kind"`
	CredentialID    string    `json:"credential_id,omitempty"`
	BindingRevision int64     `json:"binding_revision,omitempty"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

// OwnerInventoryShare is a tokenless share row the overview renders.
type OwnerInventoryShare = ownerInventoryShare

type ownerInventoryShare struct {
	ShareID           string    `json:"share_id"`
	TargetKind        string    `json:"target_kind,omitempty"`
	Revision          int64     `json:"revision,omitempty"`
	ConversationRole  string    `json:"conversation_role,omitempty"`
	OwnerSubject      string    `json:"owner_subject"`
	MachineID         string    `json:"machine_id"`
	SessionID         string    `json:"session_id"`
	SessionTitle      string    `json:"session_title"`
	Status            string    `json:"status"`
	PublicationStatus string    `json:"publication_status"`
	SelectionCount    int       `json:"selection_count"`
	IncludeFuture     bool      `json:"include_future"`
	ShowTools         bool      `json:"show_tools"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

// OwnerInventory is the manager inventory slice the overview aggregates. The root adapter fetches
// and maps the canonical inventory across the package boundary.
type OwnerInventory = ownerInventory

type ownerInventory struct {
	Ownerships        []OwnerInventorySession
	AttributionAudits []OwnerInventoryAudit
	Shares            []OwnerInventoryShare
}

type ownerSubjectsResponse struct {
	Subjects []db.OwnerSubject `json:"subjects"`
}

type adminOwnerDevice struct {
	CredentialID         string     `json:"credential_id"`
	Name                 string     `json:"name"`
	Kind                 string     `json:"kind"`
	Role                 string     `json:"role"`
	Status               string     `json:"status"`
	BindingRevision      int64      `json:"binding_revision"`
	LastSeen             *time.Time `json:"last_seen,omitempty"`
	RevokedAt            *time.Time `json:"revoked_at,omitempty"`
	AutoEnrolled         bool       `json:"auto_enrolled,omitempty"`
	ApprovedByDeviceName string     `json:"approved_by_device_name,omitempty"`
}

type adminOwnerSession struct {
	MachineID             string     `json:"machine_id"`
	MachineName           string     `json:"machine_name"`
	SessionID             string     `json:"session_id"`
	Title                 string     `json:"title"`
	UpdatedAt             *time.Time `json:"updated_at,omitempty"`
	OwnerRevision         int64      `json:"owner_revision"`
	AttributedAt          *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind  string     `json:"attribution_actor_kind,omitempty"`
	AttributionDeviceName string     `json:"attribution_device_name,omitempty"`
}

type adminOwnerShare struct {
	ShareID           string    `json:"share_id"`
	ManagerID         string    `json:"manager_id,omitempty"`
	TargetKind        string    `json:"target_kind"`
	Revision          int64     `json:"revision"`
	ConversationRole  string    `json:"conversation_role,omitempty"`
	MachineID         string    `json:"machine_id"`
	MachineName       string    `json:"machine_name"`
	SessionID         string    `json:"session_id"`
	SessionTitle      string    `json:"session_title"`
	Status            string    `json:"status"`
	PublicationStatus string    `json:"publication_status"`
	SelectionCount    int       `json:"selection_count"`
	IncludeFuture     bool      `json:"include_future"`
	ShowTools         bool      `json:"show_tools"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

type adminOwnerSubjectDetail struct {
	OwnerSubject string              `json:"owner_subject"`
	Label        string              `json:"label"`
	Revision     int64               `json:"revision"`
	Devices      []adminOwnerDevice  `json:"devices"`
	Sessions     []adminOwnerSession `json:"sessions"`
	Shares       []adminOwnerShare   `json:"shares"`
}

type adminOwnerEnrollmentAudit struct {
	AuditID               string    `json:"audit_id"`
	OwnerSubject          string    `json:"owner_subject"`
	OwnerLabel            string    `json:"owner_label,omitempty"`
	CredentialID          string    `json:"credential_id,omitempty"`
	DeviceName            string    `json:"device_name,omitempty"`
	ApprovingCredentialID string    `json:"approving_credential_id,omitempty"`
	ApprovingDeviceName   string    `json:"approving_device_name,omitempty"`
	Revision              int64     `json:"revision"`
	Action                string    `json:"action"`
	ActorKind             string    `json:"actor_kind"`
	Reason                string    `json:"reason"`
	CreatedAt             time.Time `json:"created_at"`
}

type adminSessionAttributionAudit struct {
	AuditID         string    `json:"audit_id"`
	MachineID       string    `json:"machine_id"`
	MachineName     string    `json:"machine_name"`
	SessionID       string    `json:"session_id"`
	SessionTitle    string    `json:"session_title,omitempty"`
	OwnerSubject    string    `json:"owner_subject"`
	OwnerLabel      string    `json:"owner_label,omitempty"`
	ActorKind       string    `json:"actor_kind"`
	CredentialID    string    `json:"credential_id,omitempty"`
	DeviceName      string    `json:"device_name,omitempty"`
	BindingRevision int64     `json:"binding_revision,omitempty"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

type adminOwnerOverviewResponse struct {
	Subjects          []adminOwnerSubjectDetail      `json:"subjects"`
	Managers          []OwnerManager                 `json:"managers"`
	EnrollmentAudits  []adminOwnerEnrollmentAudit    `json:"enrollment_audits,omitempty"`
	AttributionAudits []adminSessionAttributionAudit `json:"attribution_audits,omitempty"`
	InventoryPartial  bool                           `json:"inventory_partial,omitempty"`
}

// OwnerSubjectDeps binds the seven closed-admin owner-subject and device-owner routes to the
// Hub's stores, live projections, manager inventory and lifecycle. Registration, parsing,
// validation, typed wire records and error mapping live here; every collaborator is a narrow
// function port the root supplies.
type OwnerSubjectDeps = ownerSubjectDeps

type ownerSubjectDeps struct {
	HubID         func() string
	MemberRefuses func(w http.ResponseWriter) bool
	// AdminIDHash resolves the signed-in admin and writes the same failure response the root
	// adminSession helper writes when the session is missing.
	AdminIDHash func(w http.ResponseWriter, r *http.Request) (string, bool)

	Store       func() OwnerSubjectStore
	RenameStore func() OwnerRenameStore

	StoreAvailable func() bool
	DeviceTokens   func(context.Context) ([]db.DeviceToken, error)
	BindingsStore  func() OwnerBindingStore
	AutoStore      func() OwnerAutoStore
	AuditStore     func() OwnerEnrollmentAuditStore

	MachineNamesAndLiveSessions func() (map[string]string, map[string]proto.Session)
	SharingCapableManagers      func() []string
	// HasLiveMachines reports whether any machine is currently connected; used for the inventory
	// partial flag when no sharing-capable manager is reachable.
	HasLiveMachines  func() bool
	FetchInventory   func(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (OwnerInventory, bool)
	OverviewManagers func(ctx context.Context, issuer string, labels map[string]string) []OwnerManager

	ShareHeaders func(w http.ResponseWriter)

	// OnOwnerWithdrawn performs the root revocation broadcast side effects after a successful
	// device-owner withdrawal.
	OnOwnerWithdrawn func(credentialID string)
}

type ownerRoutes struct {
	d ownerSubjectDeps
}

func ownerAuditActorKind(administrator string) string {
	switch administrator {
	case db.OwnerEnrollmentActorAuto:
		return "auto"
	case "system":
		return "system"
	default:
		return "admin"
	}
}

// decodeSharingJSON reads one strict JSON object with the same 64 KiB cap and error mapping the
// root owner routes used.
func decodeSharingJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return false
	}
	return true
}

// RegisterAdminOwnerRoutes mounts the seven owner-subject and device-owner routes on the closed
// admin mux. The admin auth/CSRF middleware already ran; each handler keeps the member refusal
// gate and re-resolves the admin id hash exactly as the root wrapper did.
func RegisterAdminOwnerRoutes(mux *http.ServeMux, d OwnerSubjectDeps) {
	p := &ownerRoutes{d: d}
	mux.HandleFunc("GET /api/v1/admin/owner-subjects", p.wrap(p.listSubjects))
	mux.HandleFunc("GET /api/v1/admin/owner-subjects/overview", p.wrap(p.overview))
	mux.HandleFunc("POST /api/v1/admin/owner-subjects", p.wrap(p.createSubject))
	mux.HandleFunc("PUT /api/v1/admin/owner-subjects/{subject}", p.wrap(p.renameSubject))
	mux.HandleFunc("GET /api/v1/admin/devices/{credential_id}/owner", p.wrap(p.getDeviceOwner))
	mux.HandleFunc("PUT /api/v1/admin/devices/{credential_id}/owner", p.wrap(p.enrollDeviceOwner))
	mux.HandleFunc("DELETE /api/v1/admin/devices/{credential_id}/owner", p.wrap(p.withdrawDeviceOwner))
}

func (p *ownerRoutes) wrap(fn func(http.ResponseWriter, *http.Request, OwnerSubjectStore, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p.d.MemberRefuses(w) {
			return
		}
		s := p.d.Store()
		if s == nil || p.d.HubID() == "" {
			writeErrCode(w, 503, "authority_unavailable", i18n.Err("sharing.unavailable"))
			return
		}
		admin, ok := p.d.AdminIDHash(w, r)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		fn(w, r.WithContext(ctx), s, admin)
	}
}

func (p *ownerRoutes) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrEnrollmentConflict) {
		writeErrCode(w, 409, "enrollment_conflict", i18n.Err("sharing.conflict"))
		return
	}
	// Neither SQL errors nor caller-supplied identifiers reach errors or logs.
	writeErrCode(w, 404, "not_found", i18n.Err("sharing.not_found"))
}

func (p *ownerRoutes) listSubjects(w http.ResponseWriter, r *http.Request, s OwnerSubjectStore, _ string) {
	p.d.ShareHeaders(w)
	subjects, err := s.OwnerSubjects(r.Context(), p.d.HubID())
	if err != nil {
		p.fail(w, err)
		return
	}
	if subjects == nil {
		subjects = []db.OwnerSubject{}
	}
	writeJSON(w, ownerSubjectsResponse{Subjects: subjects})
}

func (p *ownerRoutes) overview(w http.ResponseWriter, r *http.Request, s OwnerSubjectStore, admin string) {
	p.d.ShareHeaders(w)
	issuer := p.d.HubID()
	subjects, err := s.OwnerSubjects(r.Context(), issuer)
	if err != nil {
		p.fail(w, err)
		return
	}
	details := make([]adminOwnerSubjectDetail, 0, len(subjects))
	indexBySub := make(map[string]int, len(subjects))
	for _, sub := range subjects {
		indexBySub[sub.Subject] = len(details)
		details = append(details, adminOwnerSubjectDetail{
			OwnerSubject: sub.Subject,
			Label:        sub.Label,
			Revision:     sub.Revision,
			Devices:      []adminOwnerDevice{},
			Sessions:     []adminOwnerSession{},
			Shares:       []adminOwnerShare{},
		})
	}

	labelBySub := make(map[string]string, len(subjects))
	for _, sub := range subjects {
		labelBySub[sub.Subject] = sub.Label
	}

	// Attach bound devices (active & revoked) and enrollment audits in batch Hub DB queries.
	tokByID := map[string]db.DeviceToken{}
	var enrollmentAudits []adminOwnerEnrollmentAudit
	if bs := p.d.BindingsStore(); bs != nil && p.d.StoreAvailable() {
		tokens, err := p.d.DeviceTokens(r.Context())
		if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal_error", i18n.Err("sharing.unavailable"))
			return
		}
		bindings, err := bs.OwnerBindings(r.Context(), issuer)
		if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal_error", i18n.Err("sharing.unavailable"))
			return
		}
		tokByID = make(map[string]db.DeviceToken, len(tokens))
		for _, tok := range tokens {
			tokByID[tok.ID] = tok
		}
		autoByID := map[string]db.OwnerAutoEnrollment{}
		if as := p.d.AutoStore(); as != nil {
			if autoRows, err := as.OwnerAutoEnrollments(r.Context(), issuer); err == nil {
				for _, e := range autoRows {
					autoByID[e.CredentialID] = e
				}
			}
		}
		for _, b := range bindings {
			if b.Issuer != issuer || b.Subject == nil {
				continue
			}
			idx, ok := indexBySub[*b.Subject]
			if !ok {
				continue
			}
			tok, hasTok := tokByID[b.CredentialID]
			if !hasTok {
				continue
			}
			status := "active"
			if b.Revoked || tok.RevokedAt != nil {
				status = "revoked"
			}
			dev := adminOwnerDevice{
				CredentialID:    tok.ID,
				Name:            tok.Name,
				Kind:            tok.Kind,
				Role:            tok.Role,
				Status:          status,
				BindingRevision: b.Revision,
				LastSeen:        tok.LastSeen,
				RevokedAt:       tok.RevokedAt,
			}
			if auto, ok := autoByID[tok.ID]; ok {
				dev.AutoEnrolled = true
				if auto.ApprovingCredentialID != "" {
					dev.ApprovedByDeviceName = tokByID[auto.ApprovingCredentialID].Name
				}
			}
			details[idx].Devices = append(details[idx].Devices, dev)
		}
		for i := range details {
			sort.SliceStable(details[i].Devices, func(a, b int) bool {
				if details[i].Devices[a].Status != details[i].Devices[b].Status {
					return details[i].Devices[a].Status == "active"
				}
				return details[i].Devices[a].Name < details[i].Devices[b].Name
			})
		}
	}
	if as := p.d.AuditStore(); as != nil {
		if rawAudits, err := as.OwnerEnrollmentAudits(r.Context(), issuer); err == nil && len(rawAudits) > 0 {
			enrollmentAudits = make([]adminOwnerEnrollmentAudit, 0, len(rawAudits))
			for _, a := range rawAudits {
				entry := adminOwnerEnrollmentAudit{
					AuditID:               a.AuditID,
					OwnerSubject:          a.Subject,
					OwnerLabel:            labelBySub[a.Subject],
					CredentialID:          a.CredentialID,
					ApprovingCredentialID: a.ApprovingCredentialID,
					Revision:              a.Revision,
					Action:                a.Action,
					ActorKind:             ownerAuditActorKind(a.Administrator),
					Reason:                a.Reason,
					CreatedAt:             a.CreatedAt,
				}
				if a.CredentialID != "" {
					entry.DeviceName = tokByID[a.CredentialID].Name
				}
				if a.ApprovingCredentialID != "" {
					entry.ApprovingDeviceName = tokByID[a.ApprovingCredentialID].Name
				}
				enrollmentAudits = append(enrollmentAudits, entry)
			}
		}
	}

	// Gather sessions, tokenless shares, and session attribution audits across connected sharing-capable managers (1 RPC per manager).
	machineNames, liveSessions := p.d.MachineNamesAndLiveSessions()
	partial := false
	var attributionAudits []adminSessionAttributionAudit
	managers := p.d.SharingCapableManagers()
	if len(managers) == 0 && p.d.HasLiveMachines() {
		partial = true
	}
	for _, managerID := range managers {
		inv, ok := p.d.FetchInventory(r.Context(), managerID, admin, "", true)
		if !ok {
			partial = true
			continue
		}
		for _, o := range inv.Ownerships {
			if o.OwnerSubject == nil {
				continue
			}
			idx, ok := indexBySub[*o.OwnerSubject]
			if !ok {
				continue
			}
			title := o.Title
			updatedAt := o.UpdatedAt
			if live, ok := liveSessions[o.MachineID+"\x00"+o.SessionID]; ok {
				if title == "" {
					title = live.Title
				}
				if updatedAt == nil && !live.UpdatedAt.IsZero() {
					u := live.UpdatedAt
					updatedAt = &u
				}
			}
			mName := machineNames[o.MachineID]
			if mName == "" {
				mName = o.MachineID
			}
			sess := adminOwnerSession{
				MachineID:            o.MachineID,
				MachineName:          mName,
				SessionID:            o.SessionID,
				Title:                title,
				UpdatedAt:            updatedAt,
				OwnerRevision:        o.OwnerRevision,
				AttributedAt:         o.AttributedAt,
				AttributionActorKind: o.AttributionActorKind,
			}
			if o.AttributionCredentialID != "" {
				sess.AttributionDeviceName = tokByID[o.AttributionCredentialID].Name
			}
			details[idx].Sessions = append(details[idx].Sessions, sess)
		}
		for _, a := range inv.AttributionAudits {
			mName := machineNames[a.MachineID]
			if mName == "" {
				mName = a.MachineID
			}
			title := a.SessionTitle
			if title == "" {
				if live, ok := liveSessions[a.MachineID+"\x00"+a.SessionID]; ok {
					title = live.Title
				}
			}
			entry := adminSessionAttributionAudit{
				AuditID:         a.AuditID,
				MachineID:       a.MachineID,
				MachineName:     mName,
				SessionID:       a.SessionID,
				SessionTitle:    title,
				OwnerSubject:    a.OwnerSubject,
				OwnerLabel:      labelBySub[a.OwnerSubject],
				ActorKind:       a.ActorKind,
				CredentialID:    a.CredentialID,
				BindingRevision: a.BindingRevision,
				Reason:          a.Reason,
				CreatedAt:       a.CreatedAt,
			}
			if a.CredentialID != "" {
				entry.DeviceName = tokByID[a.CredentialID].Name
			}
			attributionAudits = append(attributionAudits, entry)
		}
		for _, sh := range inv.Shares {
			idx, ok := indexBySub[sh.OwnerSubject]
			if !ok {
				continue
			}
			mName := machineNames[sh.MachineID]
			if mName == "" {
				mName = sh.MachineID
			}
			title := sh.SessionTitle
			if title == "" {
				if live, ok := liveSessions[sh.MachineID+"\x00"+sh.SessionID]; ok {
					title = live.Title
				}
			}
			targetKind := sh.TargetKind
			if targetKind == "" {
				targetKind = db.ShareTargetAgent
			}
			details[idx].Shares = append(details[idx].Shares, adminOwnerShare{
				ShareID:           sh.ShareID,
				ManagerID:         managerID,
				TargetKind:        targetKind,
				Revision:          sh.Revision,
				ConversationRole:  sh.ConversationRole,
				MachineID:         sh.MachineID,
				MachineName:       mName,
				SessionID:         sh.SessionID,
				SessionTitle:      title,
				Status:            sh.Status,
				PublicationStatus: sh.PublicationStatus,
				SelectionCount:    sh.SelectionCount,
				IncludeFuture:     sh.IncludeFuture,
				ShowTools:         sh.ShowTools,
				CreatedAt:         sh.CreatedAt,
				ExpiresAt:         sh.ExpiresAt,
			})
		}
	}
	if len(attributionAudits) > 1 {
		sort.SliceStable(attributionAudits, func(i, j int) bool {
			if !attributionAudits[i].CreatedAt.Equal(attributionAudits[j].CreatedAt) {
				return attributionAudits[i].CreatedAt.After(attributionAudits[j].CreatedAt)
			}
			return attributionAudits[i].AuditID > attributionAudits[j].AuditID
		})
		if len(attributionAudits) > 100 {
			attributionAudits = attributionAudits[:100]
		}
	}

	overviewManagers := p.d.OverviewManagers(r.Context(), issuer, labelBySub)

	writeJSON(w, adminOwnerOverviewResponse{
		Subjects:          details,
		Managers:          overviewManagers,
		EnrollmentAudits:  enrollmentAudits,
		AttributionAudits: attributionAudits,
		InventoryPartial:  partial,
	})
}

func (p *ownerRoutes) createSubject(w http.ResponseWriter, r *http.Request, s OwnerSubjectStore, admin string) {
	p.d.ShareHeaders(w)
	var req struct {
		Label  string `json:"label"`
		Reason string `json:"reason"`
	}
	if !decodeSharingJSON(w, r, &req) {
		return
	}
	out, err := s.CreateOwnerSubject(r.Context(), p.d.HubID(), req.Label, admin, req.Reason)
	if err != nil {
		p.fail(w, err)
		return
	}
	w.WriteHeader(201)
	writeJSON(w, out)
}

func (p *ownerRoutes) renameSubject(w http.ResponseWriter, r *http.Request, _ OwnerSubjectStore, admin string) {
	p.d.ShareHeaders(w)
	rs := p.d.RenameStore()
	if rs == nil {
		writeErrCode(w, 503, "authority_unavailable", i18n.Err("sharing.unavailable"))
		return
	}
	var req struct {
		Label    string `json:"label"`
		Expected int64  `json:"expected_revision"`
		Reason   string `json:"reason"`
	}
	if !decodeSharingJSON(w, r, &req) {
		return
	}
	label := strings.TrimSpace(req.Label)
	reason := strings.TrimSpace(req.Reason)
	if label == "" || len(label) > 120 || reason == "" || len(reason) > 1000 {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return
	}
	out, err := rs.RenameOwnerSubject(r.Context(), p.d.HubID(), r.PathValue("subject"), label, admin, reason, req.Expected)
	if err != nil {
		p.fail(w, err)
		return
	}
	writeJSON(w, out)
}

func (p *ownerRoutes) getDeviceOwner(w http.ResponseWriter, r *http.Request, s OwnerSubjectStore, _ string) {
	out, err := s.OwnerBinding(r.Context(), p.d.HubID(), r.PathValue("credential_id"))
	if err != nil {
		p.fail(w, err)
		return
	}
	writeJSON(w, out)
}

func (p *ownerRoutes) enrollDeviceOwner(w http.ResponseWriter, r *http.Request, s OwnerSubjectStore, admin string) {
	var req struct {
		Subject  string `json:"owner_subject"`
		Expected int64  `json:"expected_revision"`
		Reason   string `json:"reason"`
	}
	if !decodeSharingJSON(w, r, &req) {
		return
	}
	out, err := s.EnrollOwner(r.Context(), p.d.HubID(), r.PathValue("credential_id"), req.Subject, admin, req.Reason, req.Expected)
	if err != nil {
		p.fail(w, err)
		return
	}
	writeJSON(w, out)
}

func (p *ownerRoutes) withdrawDeviceOwner(w http.ResponseWriter, r *http.Request, s OwnerSubjectStore, admin string) {
	var req struct {
		Expected int64  `json:"expected_revision"`
		Reason   string `json:"reason"`
	}
	if !decodeSharingJSON(w, r, &req) {
		return
	}
	id := r.PathValue("credential_id")
	out, err := s.WithdrawOwner(r.Context(), p.d.HubID(), id, admin, req.Reason, req.Expected)
	if err != nil {
		p.fail(w, err)
		return
	}
	p.d.OnOwnerWithdrawn(id)
	writeJSON(w, out)
}
