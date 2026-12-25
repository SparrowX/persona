package httpauth

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The hub's own admin overview, hub-name, doctor and restart routes. The Hub keeps the hub.json persistence,
// the doctor run and the restart execution; this file owns registration, request/response records, validation,
// response assembly and error mapping behind narrow function ports on Deps.

// AdminManager is one row of GET /api/v1/admin/managers (the subset the admin page shows). The exported alias
// over the root's original unexported record name keeps the application layer at zero app-exported-record.
type AdminManager = adminManagerView

type adminManagerView struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Online   bool       `json:"online"`
	Default  bool       `json:"default,omitempty"`
	Builtin  bool       `json:"builtin,omitempty"`
	Host     string     `json:"host,omitempty"`
	Version  string     `json:"version,omitempty"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}

type adminManagersView struct {
	Managers []AdminManager `json:"managers"`
	Default  string         `json:"default"`
}

type adminHubOverview struct {
	Hub       adminHubInfo       `json:"hub"`
	Listen    string             `json:"listen"`
	PublicURL string             `json:"public_url"`
	TLS       *adminHubTLS       `json:"tls"`
	Endpoints []EndpointView     `json:"endpoints"`
	Machines  adminMachineCounts `json:"machines"`
	Devices   int                `json:"devices"`
	Restart   RestartView        `json:"restart"`
}

type adminHubInfo struct {
	HubID       string    `json:"hub_id"`
	Name        string    `json:"name"`
	NameSet     bool      `json:"name_set"`
	DefaultName string    `json:"default_name"`
	Version     string    `json:"version"`
	StartedAt   time.Time `json:"started_at"`
	OS          string    `json:"os"`
	Arch        string    `json:"arch"`
	Container   bool      `json:"container"`
	CanRestart  bool      `json:"can_restart"`
}

type adminHubTLS struct {
	Listen string `json:"listen"`
	Port   int    `json:"port"`
	FP     string `json:"fp"`
	FPNext string `json:"fp_next,omitempty"`
}

type adminMachineCounts struct {
	Total  int `json:"total"`
	Online int `json:"online"`
}

type adminHubNameRequest struct {
	Name *string `json:"name"`
}

type adminHubNameResponse struct {
	Name    string      `json:"name"`
	NameSet bool        `json:"name_set"`
	Restart RestartView `json:"restart"`
}

// DoctorItem is one check line of POST /api/v1/admin/doctor.
type DoctorItem = doctorItem

type doctorItem struct {
	Level  string `json:"level"` // ok | problem | info
	Item   string `json:"item"`
	Detail string `json:"detail"`
}

// DoctorReport is the port's already-worded report, with non-nil item/next lists.
type DoctorReport = doctorReport

type doctorReport struct {
	Items []DoctorItem
	Next  []string
}

type hubOK struct {
	OK bool `json:"ok"`
}

// RegisterHubRoutes mounts the hub admin overview/name/doctor/restart routes on the closed signed-in admin mux,
// at the same point as the root's former h.adminHubRoutes registrar.
func (a *Admin) RegisterHubRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/admin/managers", a.HandleManagers)
	mux.HandleFunc("GET /api/v1/admin/overview", a.HandleOverview)
	mux.HandleFunc("PUT /api/v1/admin/hub", a.HandleHubName)
	mux.HandleFunc("POST /api/v1/admin/doctor", a.HandleDoctor)
	mux.HandleFunc("POST /api/v1/admin/restart", a.HandleRestart)
}

// HandleManagers is GET /api/v1/admin/managers.
func (a *Admin) HandleManagers(w http.ResponseWriter, r *http.Request) {
	d := a.d
	def, managers, err := d.AdminManagers(r.Context())
	if writeClientClosedRequest(w, r) {
		return
	}
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, adminManagersView{Managers: managers, Default: def})
}

// HandleOverview is GET /api/v1/admin/overview.
func (a *Admin) HandleOverview(w http.ResponseWriter, r *http.Request) {
	d := a.d
	total, online := 0, 0
	for _, m := range d.Machines.MachineList() {
		total++
		if m.Online {
			online++
		}
	}
	devices := 0
	if store, ok := d.DeviceStore(); ok {
		if list, err := store.DeviceTokens(r.Context()); err == nil {
			for _, dev := range list {
				if dev.RevokedAt == nil {
					devices++
				}
			}
		}
	}
	writeJSON(w, adminHubOverview{
		Hub: adminHubInfo{
			HubID:       d.HubID(),
			Name:        d.HubName(),
			NameSet:     d.ConfiguredName() != "",
			DefaultName: d.DefaultName(),
			Version:     d.Version(),
			StartedAt:   d.StartedAt(),
			OS:          runtime.GOOS,
			Arch:        runtime.GOARCH,
			Container:   d.Container(),
			CanRestart:  d.Supervised(),
		},
		Listen:    d.Listen,
		PublicURL: d.PublicURL,
		TLS:       a.hubTLS(),
		Endpoints: d.Endpoints(),
		Machines:  adminMachineCounts{Total: total, Online: online},
		Devices:   devices,
		Restart:   d.PendingRestart(d.RequestLang(r)),
	})
}

// hubTLS projects the TLS listener and pin into the overview record, nil when the hub has no TLS listener.
func (a *Admin) hubTLS() *adminHubTLS {
	port, fp, fpNext := a.d.TLSPins()
	pub := a.d.Public()
	if pub.TLSListen == "" && port == 0 {
		return nil
	}
	return &adminHubTLS{Listen: pub.TLSListen, Port: port, FP: fp, FPNext: fpNext}
}

// HandleHubName is PUT /api/v1/admin/hub.
func (a *Admin) HandleHubName(w http.ResponseWriter, r *http.Request) {
	d := a.d
	var in adminHubNameRequest
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if len([]rune(name)) > 40 || strings.ContainsAny(name, "\n\r\t") {
			writeErrCode(w, http.StatusBadRequest, "invalid_name", i18n.Err("hub-admin_hub.invalid_name"))
			return
		}
		err := EditHubJSON(d.Dir, func(o *JSONObject) error {
			if name == "" {
				o.Del("name")
				return nil
			}
			return o.Set("name", name)
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		d.ApplyHubName(name)
		a.logf("admin: hub name set to %q", name)
		d.SendLinkEndpoints() // the links show it (the Mac menu bar)
	}
	writeJSON(w, adminHubNameResponse{
		Name:    d.HubName(),
		NameSet: d.ConfiguredName() != "",
		Restart: d.PendingRestart(d.RequestLang(r)),
	})
}

// HandleDoctor is POST /api/v1/admin/doctor.
func (a *Admin) HandleDoctor(w http.ResponseWriter, r *http.Request) {
	if !a.doctorMu.TryLock() {
		writeErrCode(w, http.StatusConflict, "busy", errors.New("a check is already running"))
		return
	}
	defer a.doctorMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// The same checks as `personad hub doctor`, worded in the page's language (#5520) rather than parsed back out
	// of the terminal's text.
	report := a.d.Doctor(ctx, a.d.DoctorDir(), a.d.RequestLang(r))
	writeJSON(w, adminDoctorResponse{Items: report.Items, Next: report.Next, RanAt: time.Now().UTC()})
}

type adminDoctorResponse struct {
	Items []DoctorItem `json:"items"`
	Next  []string     `json:"next"`
	RanAt time.Time    `json:"ran_at"`
}

// HandleRestart is POST /api/v1/admin/restart.
func (a *Admin) HandleRestart(w http.ResponseWriter, r *http.Request) {
	d := a.d
	if !d.Supervised() {
		writeErrCode(w, http.StatusConflict, "not_supervised",
			errors.New("nothing would start the hub again: restart it where it runs (systemctl --user restart personad, docker compose restart hub)"))
		return
	}
	writeJSON(w, hubOK{OK: true})
	_ = http.NewResponseController(w).Flush()
	go func() {
		time.Sleep(300 * time.Millisecond) // the answer gets out first
		d.Restart()
	}()
}

// writeClientClosedRequest answers a canceled request with the de facto 499 status before the caller writes its
// 503. It mirrors the root and federation helpers for the roster/overview read paths.
func writeClientClosedRequest(w http.ResponseWriter, r *http.Request) bool {
	if r != nil && errors.Is(r.Context().Err(), context.Canceled) {
		w.WriteHeader(statusClientClosedRequest)
		return true
	}
	return false
}

const statusClientClosedRequest = 499
