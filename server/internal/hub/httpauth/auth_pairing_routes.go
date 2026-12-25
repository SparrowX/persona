package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

// PairCode is the short-lived pairing-code wire record the POST /api/v1/auth/pair-codes route
// returns. It mirrors the root pairCode shape; the root keeps the concrete code core (including
// its pairURL helper used by white-box tests) and maps it across this port boundary. It is an
// exported alias to an unexported record, the route-package ratchet shape.
type PairCode = pairCode

type pairCode struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	URL       string    `json:"url"`
	HubID     string    `json:"hub_id"`
	FP        string    `json:"fp"`
	FPNext    string    `json:"fp_next,omitempty"`
	TLSPort   int       `json:"tls_port"`
	Alt       []string  `json:"alt"`
	// Via: public HTTPS endpoints of online mesh members that forward pairing and app traffic to the center, or carry a
	// computer's Persona Link to it (its tunnel address in alt). Omitted when empty (single hub, no qualifying members).
	Via []string `json:"via,omitempty"`
	// ViaFP: per-member SPKI SHA-256 pins aligned 1:1 with Via for direct-TLS member endpoints;
	// empty string slots mark public-CA reverse-proxied member hostnames. Omitted when no Via carries a pin.
	ViaFP []string `json:"via_fp,omitempty"`
	// ViaFPNext: per-member staged next SPKI SHA-256 pins aligned 1:1 with Via; omitted when none is staged.
	ViaFPNext []string `json:"via_fp_next,omitempty"`
	// Machine: made for that machine's persona-link (`personad hub pair --machine`); the URL is then persona://link?….
	Machine string `json:"machine,omitempty"`
	PairURL string `json:"pair_url"`
}

// newPairQR renders text into the shared QR image wire shape.
func newPairQR(text string) (*QRImage, error) {
	rows, size, err := QRRows(text)
	if err != nil {
		return nil, err
	}
	return &QRImage{Size: size, Rows: rows}, nil
}

// MachineAddRequest is pair-codes' "add": the computer to add (a link one: it dials the hub).
type MachineAddRequest = machineAddRequest

type machineAddRequest struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	OS      string `json:"os"`
	Icon    string `json:"icon"`
	Manager string `json:"manager"`
}

// PairCodeReply is a pairing code with what a signed-in device shows for it: the QR code of the
// app's pairing link and, asked with {"web": the page's address}, the link that signs a browser
// in and its QR code (#2731). The computer-code branch is answered by the root collaborator.
type PairCodeReply = pairCodeReply

type pairCodeReply struct {
	*PairCode
	QR     *QRImage `json:"qr,omitempty"`
	WebURL string   `json:"web_url,omitempty"`
	WebQR  *QRImage `json:"web_qr,omitempty"`
	// A computer's code (docs/assistant/onboarding.md 5.3): its name, whether it waits to be confirmed (pending / confirmed),
	// whether it was added now, the command that pairs its Persona Link and the line that installs and pairs a node
	// by system (only linux, when the hub knows the site it was published on).
	Name    string            `json:"name,omitempty"`
	Trust   string            `json:"trust,omitempty"`
	Added   bool              `json:"added,omitempty"`
	Command string            `json:"command,omitempty"`
	Install map[string]string `json:"install,omitempty"`
	// Manager is the manager the computer belongs to now (entryOwner): the one add.manager named, unless it could not
	// be. A hub from before add.manager leaves it out (and adds every computer to the carrier).
	Manager string `json:"manager,omitempty"`
}

// PairCaller is the small principal/source slice the pair-codes authorization decision needs.
type PairCaller = pairCaller

type pairCaller struct {
	ID       string
	Name     string
	Trusted  bool
	Loopback bool
}

// PairCodeDeps binds POST /api/v1/auth/pair-codes to the Hub's authorization, source and pairing
// core. Registration, parsing, validation, typed wire records and error mapping live here; every
// collaborator is a narrow function port the root supplies.
type PairCodeDeps = pairCodeDeps

type pairCodeDeps struct {
	Caller         func(r *http.Request) PairCaller
	StoreAvailable func() bool

	// ServeComputerCode handles the machine/add branches and writes its own response.
	ServeComputerCode func(w http.ResponseWriter, r *http.Request, fromDevice bool, machine string, add *MachineAddRequest)

	IsMember       func() bool
	MeshPairCode   func(ctx context.Context) (*PairCode, error)
	NewAppPairCode func(ctx context.Context, primary string) (*PairCode, error)
	AppPairURL     func() string
	PublicURL      func() string

	Logf func(format string, args ...any)
}

type pairCodeRoutes struct {
	d pairCodeDeps
}

// RegisterPairCodeRoute mounts POST /api/v1/auth/pair-codes on the protected api mux, at the same
// point in registerAPIRoutes as the old h.pairRoutes registrar.
func RegisterPairCodeRoute(mux *http.ServeMux, d PairCodeDeps) {
	p := &pairCodeRoutes{d: d}
	mux.HandleFunc("POST /api/v1/auth/pair-codes", p.create)
}

func (p *pairCodeRoutes) create(w http.ResponseWriter, r *http.Request) {
	caller := p.d.Caller(r)
	fromDevice := caller.ID != ""
	sourceLoopback := caller.Loopback
	if fromDevice {
		// A device with full access can already add devices (POST /api/v1/auth/tokens); this code is safer to
		// hand over: it expires in ten minutes and is traded once. Not from a pairing code itself (no chain of
		// codes), the watch, a link, a peer or an extension.
		if !caller.Trusted {
			writeErr(w, http.StatusForbidden, errors.New("this device may not pair other devices"))
			return
		}
	} else if !sourceLoopback {
		writeErr(w, http.StatusForbidden, errors.New("pairing codes require the master token over loopback"))
		return
	}
	if !p.d.StoreAvailable() {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	// {"machine": id} makes a code for that link machine's persona-link (link.go), {"add": {…}} adds the computer
	// first (machines_add.go); no body, one for an app.
	var req struct {
		Machine string             `json:"machine"`
		Add     *MachineAddRequest `json:"add"`
		Web     string             `json:"web"`
	}
	b, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if readErr != nil {
		writeBodyErr(w, readErr, readErr)
		return
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	if req.Machine != "" || req.Add != nil {
		if req.Web != "" {
			writeErr(w, http.StatusBadRequest, errors.New("web is for a code that pairs an app or a browser"))
			return
		}
		if req.Machine != "" && req.Add != nil {
			writeErr(w, http.StatusBadRequest, errors.New("machine or add, not both (add.id names the computer to add)"))
			return
		}
		p.d.ServeComputerCode(w, r, fromDevice, req.Machine, req.Add)
		return
	}
	web := ""
	if req.Web != "" {
		var err error
		if web, err = WebSignInBase(req.Web); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	var pc *PairCode
	var err error
	if p.d.IsMember() {
		// An app pairs with the center: devices are the center's (plan-hub-center.md 3).
		pc, err = p.d.MeshPairCode(r.Context())
	} else {
		primary := p.d.PublicURL()
		if sourceLoopback {
			primary = p.d.AppPairURL()
		}
		pc, err = p.d.NewAppPairCode(r.Context(), primary)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	reply := PairCodeReply{PairCode: pc}
	if reply.QR, err = newPairQR(pc.PairURL); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if web != "" {
		reply.WebURL = web + "#token=" + url.QueryEscape(pc.Token)
		if reply.WebQR, err = newPairQR(reply.WebURL); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	if fromDevice {
		p.d.Logf("pairing code made by device %q (%s)", caller.Name, caller.ID)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, reply)
}
