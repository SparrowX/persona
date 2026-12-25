package hub

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerAuthStore interface {
	OwnerSubjects(context.Context, string) ([]db.OwnerSubject, error)
	CreateOwnerSubject(context.Context, string, string, string, string) (db.OwnerSubject, error)
	OwnerBinding(context.Context, string, string) (db.OwnerBinding, error)
	EnrollOwner(context.Context, string, string, string, string, string, int64) (db.OwnerBinding, error)
	WithdrawOwner(context.Context, string, string, string, string, int64) (db.OwnerBinding, error)
	AdmitOwner(context.Context, string, string) (db.OwnerBinding, func(), error)
}

type ownerRenameStore interface {
	RenameOwnerSubject(context.Context, string, string, string, string, string, int64) (db.OwnerSubject, error)
}

type singleOwnerClaimStore interface {
	IsSoleOwnerSubject(context.Context, string, string) (bool, error)
	AdmitOwnerWithSingleOwnerFence(context.Context, string, string) (db.OwnerBinding, bool, func(), error)
}

type ownerEnrollmentAuditStore interface {
	OwnerEnrollmentAudits(context.Context, string) ([]db.OwnerEnrollmentAudit, error)
}

// managerInventorySession is the canonical inventory row declared in
// hub/publicshare (SHARE-1); the root aliases the historical name.
type managerInventorySession = publicshare.ManagerInventorySession

type managerInventoryAttributionAudit struct {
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

type managerInventoryShare struct {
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

type managerInventoryResponse struct {
	Ownerships        []managerInventorySession          `json:"ownerships"`
	Candidates        []managerInventorySession          `json:"candidates,omitempty"`
	Sessions          []managerInventorySession          `json:"sessions,omitempty"`
	Shares            []managerInventoryShare            `json:"shares,omitempty"`
	AttributionAudits []managerInventoryAttributionAudit `json:"attribution_audits,omitempty"`
}

func (h *Hub) ownerAuthStore() ownerAuthStore     { s, _ := h.store.(ownerAuthStore); return s }
func (h *Hub) ownerRenameStore() ownerRenameStore { s, _ := h.store.(ownerRenameStore); return s }
func (h *Hub) singleOwnerClaimStore() singleOwnerClaimStore {
	s, _ := h.store.(singleOwnerClaimStore)
	return s
}
func (h *Hub) ownerEnrollmentAuditStore() ownerEnrollmentAuditStore {
	s, _ := h.store.(ownerEnrollmentAuditStore)
	return s
}

func (h *Hub) sharingCapableManagers() []string {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	var ids []string
	for id, c := range h.bus.current {
		if c != nil && !c.ended && !c.replaced && slices.Contains(c.presence.Capabilities, devicewire.SharingCapability) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (h *Hub) fetchManagerSharingInventory(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (managerInventoryResponse, bool) {
	var out managerInventoryResponse
	if managerID == "" || !h.sharing().ShareManagerCapable(managerID) {
		return out, false
	}
	q := url.Values{}
	if machineID != "" {
		q.Set("machine_id", machineID)
	}
	if includeShares {
		q.Set("include_shares", "1")
	} else {
		q.Set("include_shares", "0")
	}
	caller := devicewire.Caller{
		Kind:         devicewire.CallerKindAdmin,
		Issuer:       h.hubID(),
		CredentialID: devicewire.CredentialID(adminHash),
		AdmissionID:  devicewire.AdmissionID(rand.Text()),
	}
	req := assistantwire.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/admin/sharing/inventory",
		Query:  q.Encode(),
		Caller: &caller,
		Header: map[string][]string{
			assistantwire.RoleHeader:  {string(caller.Kind)},
			assistantwire.AdminHeader: {"1"},
		},
	}
	res, err := buswire.Call(ctx, h.managerCaller(managerID), assistantwire.HTTPMethod, req)
	if err != nil || res.Status != http.StatusOK || len(res.Body) > 4<<20 {
		return out, false
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return out, false
	}
	return out, true
}

func (h *Hub) machineNamesAndLiveSessions() (map[string]string, map[string]proto.Session) {
	names := map[string]string{}
	for _, m := range h.adminMachines() {
		if m.Name != "" {
			names[m.ID] = m.Name
		}
	}
	live := map[string]proto.Session{}
	for _, m := range h.machinesNow() {
		if (names[m.cfg.ID] == "" || names[m.cfg.ID] == m.cfg.ID) && m.cfg.Name != "" {
			names[m.cfg.ID] = m.cfg.Name
		}
		if names[m.cfg.ID] == "" {
			names[m.cfg.ID] = m.cfg.ID
		}
		for _, s := range m.keptSessions() {
			live[m.cfg.ID+"\x00"+s.SessionID] = s
		}
	}
	for _, m := range h.adminMachines() {
		if names[m.ID] == "" {
			names[m.ID] = m.ID
		}
	}
	return names, live
}

// Only the closed admin mux mounts these routes. It owns persisted-session,
// access-scope and CSRF validation before these handlers run. The HTTP layer lives in
// hub/httpauth (H13, #34788); this is the narrow Deps adapter to the Hub's stores and projections.
func (h *Hub) adminOwnerRoutes(mux *http.ServeMux) {
	httpauth.RegisterAdminOwnerRoutes(mux, h.ownerSubjectDeps())
}

func (h *Hub) ownerSubjectDeps() httpauth.OwnerSubjectDeps {
	return httpauth.OwnerSubjectDeps{
		HubID:         h.hubID,
		MemberRefuses: h.memberRefuses,
		AdminIDHash: func(w http.ResponseWriter, r *http.Request) (string, bool) {
			admin, ok := h.adminSession(w, r)
			if !ok {
				return "", false
			}
			return admin.IDHash, true
		},
		Store: func() httpauth.OwnerSubjectStore {
			s, _ := h.store.(httpauth.OwnerSubjectStore)
			return s
		},
		RenameStore: func() httpauth.OwnerRenameStore {
			s, _ := h.store.(httpauth.OwnerRenameStore)
			return s
		},
		StoreAvailable: func() bool { return h.store != nil },
		DeviceTokens:   func(ctx context.Context) ([]db.DeviceToken, error) { return h.store.DeviceTokens(ctx) },
		BindingsStore:  h.ownerBindingsStore,
		AutoStore:      h.ownerAutoEnrollmentsStore,
		AuditStore: func() httpauth.OwnerEnrollmentAuditStore {
			return h.ownerEnrollmentAuditStore()
		},
		MachineNamesAndLiveSessions: h.machineNamesAndLiveSessions,
		SharingCapableManagers:      h.sharingCapableManagers,
		HasLiveMachines:             func() bool { return len(h.machinesNow()) > 0 },
		FetchInventory: func(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (httpauth.OwnerInventory, bool) {
			inv, ok := h.fetchManagerSharingInventory(ctx, managerID, adminHash, machineID, includeShares)
			if !ok {
				return httpauth.OwnerInventory{}, false
			}
			return ownerInventoryToHTTP(inv), true
		},
		OverviewManagers: func(ctx context.Context, issuer string, labels map[string]string) []httpauth.OwnerManager {
			managers := h.sharing().AdminOverviewManagers(ctx, issuer, labels)
			if managers == nil {
				return nil
			}
			out := make([]httpauth.OwnerManager, len(managers))
			for i, m := range managers {
				out[i] = httpauth.OwnerManager{
					ID:              m.ID,
					Name:            m.Name,
					Online:          m.Online,
					SharingCapable:  m.SharingCapable,
					OwnerSubject:    m.OwnerSubject,
					OwnerLabel:      m.OwnerLabel,
					BindingRevision: m.BindingRevision,
					BoundAt:         m.BoundAt,
					AutoBound:       m.AutoBound,
				}
			}
			return out
		},
		ShareHeaders: publicshare.ShareHeaders,
		OnOwnerWithdrawn: func(id string) {
			h.revoked(id)
			h.sendRevocations(newlyReachable(nil, h.meshView()))
		},
	}
}

func ownerInventoryToHTTP(in managerInventoryResponse) httpauth.OwnerInventory {
	out := httpauth.OwnerInventory{
		Ownerships: make([]httpauth.OwnerInventorySession, len(in.Ownerships)),
	}
	for i, s := range in.Ownerships {
		out.Ownerships[i] = httpauth.OwnerInventorySession{
			MachineID:               s.MachineID,
			SessionID:               s.SessionID,
			Title:                   s.Title,
			UpdatedAt:               s.UpdatedAt,
			OwnerSubject:            s.OwnerSubject,
			OwnerRevision:           s.OwnerRevision,
			AttributedAt:            s.AttributedAt,
			AttributionActorKind:    s.AttributionActorKind,
			AttributionCredentialID: s.AttributionCredentialID,
		}
	}
	out.AttributionAudits = make([]httpauth.OwnerInventoryAudit, len(in.AttributionAudits))
	for i, a := range in.AttributionAudits {
		out.AttributionAudits[i] = httpauth.OwnerInventoryAudit{
			AuditID:         a.AuditID,
			MachineID:       a.MachineID,
			SessionID:       a.SessionID,
			SessionTitle:    a.SessionTitle,
			OwnerSubject:    a.OwnerSubject,
			ActorKind:       a.ActorKind,
			CredentialID:    a.CredentialID,
			BindingRevision: a.BindingRevision,
			Reason:          a.Reason,
			CreatedAt:       a.CreatedAt,
		}
	}
	out.Shares = make([]httpauth.OwnerInventoryShare, len(in.Shares))
	for i, sh := range in.Shares {
		out.Shares[i] = httpauth.OwnerInventoryShare{
			ShareID:           sh.ShareID,
			TargetKind:        sh.TargetKind,
			Revision:          sh.Revision,
			ConversationRole:  sh.ConversationRole,
			OwnerSubject:      sh.OwnerSubject,
			MachineID:         sh.MachineID,
			SessionID:         sh.SessionID,
			SessionTitle:      sh.SessionTitle,
			Status:            sh.Status,
			PublicationStatus: sh.PublicationStatus,
			SelectionCount:    sh.SelectionCount,
			IncludeFuture:     sh.IncludeFuture,
			ShowTools:         sh.ShowTools,
			CreatedAt:         sh.CreatedAt,
			ExpiresAt:         sh.ExpiresAt,
		}
	}
	return out
}
