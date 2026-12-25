package hub

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// AdminConfig is hub.json's "admin" section. The record and its rules live in hub/httpauth/admin_config.go; the root
// keeps this alias so every existing construction (AdminConfig{Access: accessLAN, …}) and JSON tag stays identical.
type AdminConfig = httpauth.AdminConfig

const firstSetupCode = httpauth.FirstSetupCode

const (
	accessLoopback = httpauth.AccessLoopback
	accessLAN      = httpauth.AccessLAN
	accessCIDRs    = httpauth.AccessCIDRs
	accessAny      = httpauth.AccessAny
)

func validAccess(s string) bool { return httpauth.ValidAccess(s) }

func parseCIDRs(list []string) ([]netip.Prefix, error) { return httpauth.ParseCIDRs(list) }

func splitList(s string) []string { return httpauth.SplitList(s) }

func adminEnv() *AdminConfig { return httpauth.AdminEnv() }

// jsonObject is hub.json as an edit sees it; the manager's editor is the same one the package uses.
type jsonObject = httpauth.JSONObject

var (
	parseJSONObject = managerconf.ParseObject
	marshalNoEscape = managerconf.MarshalNoEscape
)

func editHubJSON(dir string, edit func(o *jsonObject) error) error {
	return httpauth.EditHubJSON(dir, edit)
}

func readHubJSON(dir string) (*jsonObject, error) { return httpauth.ReadHubJSON(dir) }

// The overview page's restart projection, hub.json disk view, live name and admin reload core stay in the root;
// the five admin overview/hub/doctor/restart routes themselves are registered in hub/httpauth.

type restartView struct {
	Required bool     `json:"required"`
	Reasons  []string `json:"reasons"`
}

// diskConfig is hub.json as it is on disk now, with the environment's overrides like the running hub's.
func (h *Hub) diskConfig() (*Config, error) {
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err != nil {
		return nil, err
	}
	// The same defaults LoadConfig starts from (no public_url or machines in the file means the default ones).
	cfg := defaultConfig()
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, err
	}
	cfg.applyEnv()
	return cfg, nil
}

// pendingRestart lists what hub.json says that the running hub does not do yet: it read the file when it started.
func (h *Hub) pendingRestart(l i18n.Lang) restartView {
	v := restartView{Reasons: []string{}}
	disk, err := h.diskConfig()
	if err != nil {
		return v
	}
	// A switch to Persona Link, or back, is taken at once (link_switch.go kindLive): the running entry's kind.
	liveKind := map[string]string{}
	for _, mc := range h.cfgEntries() {
		if _, dup := liveKind[mc.ID]; !dup {
			liveKind[mc.ID] = mc.Kind
		}
	}
	running := map[string]MachineConfig{}
	for _, m := range h.cfg.Machines {
		if kind, ok := liveKind[m.ID]; ok {
			m.Kind = kind
		}
		running[m.ID] = m
	}
	for _, m := range h.addedLive() { // added while running: already connecting (devices_handover.go addMachineLive)
		running[m.ID] = m
	}
	seen := map[string]bool{}
	for _, m := range disk.Machines {
		seen[m.ID] = true
		was, ok := running[m.ID]
		switch {
		case !ok:
			v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_add_computer", i18n.Args{"id": m.ID}))
		case !reflect.DeepEqual(was.withoutName(), m.withoutName()): // a name is taken at once (machine_rename.go)
			v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_computer_settings", i18n.Args{"id": m.ID}))
		}
	}
	gone := []string{}
	for id := range running {
		// One its manager keeps now left hub.json without a restart, and one removed from its own list is gone already
		// (machines_kept.go).
		if !seen[id] && h.keptBy(id) == "" && (h.knownEntry(id) != nil || h.machineByID(id) != nil) {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_remove_computer", i18n.Args{"id": id}))
	}
	if disk.Listen != h.cfg.Listen {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_listen"))
	}
	if disk.PublicURL != h.cfg.PublicURL {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_public_url"))
	}
	was, now := h.cfg.Public, disk.Public
	if was.TLSListen != now.TLSListen || was.CertFile != now.CertFile || was.KeyFile != now.KeyFile {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_tls"))
	}
	if !reflect.DeepEqual(was.Advertise, now.Advertise) || !reflect.DeepEqual(was.AdvertiseIPv6, now.AdvertiseIPv6) ||
		!reflect.DeepEqual(was.AdvertiseLAN, now.AdvertiseLAN) {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_advertise"))
	}
	v.Required = len(v.Reasons) > 0
	return v
}

// configuredHubName is hub.json's "name" as the admin UI last set it ("" when unset): hubName reads it through here so
// a change shows without a restart (h.cfg never changes while the hub runs).
func (h *Hub) configuredHubName() string {
	h.admin.mu.Lock()
	defer h.admin.mu.Unlock()
	if h.admin.name != nil {
		return *h.admin.name
	}
	return strings.TrimSpace(h.cfg.Name)
}

// adminReload reads hub.json's "admin" and "name" again: what `personad hub admin access` changed on this machine.
func (h *Hub) adminReload() error {
	o, err := readHubJSON(h.cfg.dir)
	if err != nil {
		return err
	}
	var file AdminConfig
	if raw, ok := o.Get("admin"); ok {
		if err := json.Unmarshal(raw, &file); err != nil {
			return err
		}
	}
	var name string
	if raw, ok := o.Get("name"); ok {
		_ = json.Unmarshal(raw, &name)
	}
	h.adminInit()
	h.admin.mu.Lock()
	name = strings.TrimSpace(name)
	h.admin.file, h.admin.name, h.admin.env = file, &name, adminEnv()
	h.admin.mu.Unlock()
	h.logf("admin: access is now %s", h.adminScope().access)
	return nil
}

// adminHubRoutes is the white-box registration seam the admin mux calls; the HTTP mechanics live in hub/httpauth
// behind Deps.
func (h *Hub) adminHubRoutes(mux *http.ServeMux) {
	h.adminCore().RegisterHubRoutes(mux)
}
