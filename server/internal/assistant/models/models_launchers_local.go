package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A launcher that is the computer's own CLI (proto.ManagedLauncher.Local, docs/integrations/launchers.md "This
// computer's CLI"): the program signs in and reaches its gateway by itself. Only what the owner registered decides
// that, never the launcher's name.

func (in LauncherInput) local() bool { return in.Local != nil && *in.Local }

// RegisteredOn says whether l is registered for machine. A local launcher exists only on the computers in its scope:
// elsewhere its name is the computer's own launcher's, as if nothing were stored. Every other launcher is registered
// everywhere (its scope refuses it).
func (c *Component) RegisteredOn(l StoredLauncher, machine string) bool {
	return !l.Local || machine == "" || l.Share != ShareNone && (l.Share != ShareSelected || c.inScopeList(l.ScopeMachines, machine))
}

// ManagedOn is ManagedNamed for a use on machine: a local launcher not registered there is none.
func (c *Component) ManagedOn(ctx context.Context, machine, name string) (StoredLauncher, bool) {
	l, ok := c.ManagedNamed(ctx, name)
	if !ok || !c.RegisteredOn(l, machine) {
		return StoredLauncher{}, false
	}
	return l, true
}

// ownUnderRegisteredName: a computer's own launcher whose name a local registration holds. A client is not given it:
// an app keys a launcher by its name, and hiding one deletes by name, which would remove the registration.
func ownUnderRegisteredName(stored []StoredLauncher, name, source string) bool {
	return compat.Source(source) != "persona" &&
		slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Local && l.Name == name })
}

// shownProviders is providers as a client is given them.
func (c *Component) shownProviders(ctx context.Context, providers []ModelProvider) []ModelProvider {
	stored := c.StoredLaunchers(ctx)
	return slices.DeleteFunc(slices.Clone(providers), func(p ModelProvider) bool {
		name, ok := strings.CutPrefix(p.ID, "launcher.")
		return ok && ownUnderRegisteredName(stored, name, p.Source)
	})
}

// localCheckMachine is where "Test" runs a local launcher when no computer is named: the assistant's if the
// registration covers it, else the first online one it covers. Elsewhere the name is that computer's own launcher,
// whose answer would say nothing of the registration. "" for any other launcher: the assistant's, as before.
func (c *Component) localCheckMachine(ctx context.Context, name string) (string, error) {
	l, ok := c.ManagedNamed(ctx, name)
	if !ok || !l.Local {
		return "", nil
	}
	if id := c.host.Settings(ctx).machineID; id != "" && c.RegisteredOn(l, id) {
		return id, nil
	}
	for _, d := range c.host.DeviceList(ctx) {
		if d.Reachable && c.RegisteredOn(l, d.ID) {
			return d.ID, nil
		}
	}
	return "", errNoLauncherCheckMachine
}

// HasLocalLauncher says whether machine has a launcher registered as its own CLI, from the cached stored list; true
// when that list cannot be read.
func (c *Component) HasLocalLauncher(ctx context.Context, machine string) bool {
	list, known := c.StoredLaunchersKnown(ctx)
	return !known || slices.ContainsFunc(list, func(l StoredLauncher) bool { return l.Local && c.RegisteredOn(l, machine) })
}

// localProvider says whether provider is a local registration's.
func (c *Component) localProvider(ctx context.Context, provider string) bool {
	name, ok := strings.CutPrefix(provider, "launcher.")
	l, found := c.ManagedNamed(ctx, name)
	return ok && found && l.Local
}

// registeredElsewhere: v is a local registration that does not cover machine, where the name is the computer's own
// launcher.
func (c *Component) registeredElsewhere(v ModelProvider, stored []StoredLauncher, machine string) bool {
	return v.Source == "persona" && slices.ContainsFunc(stored, func(l StoredLauncher) bool {
		return v.ID == "launcher."+l.Name && !c.RegisteredOn(l, machine)
	})
}

// storedOn answers whether a name is a stored launcher's on machine: a local one only where it is registered.
func (c *Component) storedOn(ctx context.Context) func(machine, name string) bool {
	stored := c.StoredLaunchers(ctx)
	return func(machine, name string) bool {
		return slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name && c.RegisteredOn(l, machine) })
	}
}

// localNodeAnnounced says whether machine's connected node runs local launchers. A node that does not would ignore
// Local and start it as a gateway launcher with no gateway. Offline and unknown count as no.
func (c *Component) localNodeAnnounced(machine string) bool {
	nodes, ok := c.host.PhysicalDeviceLayer().(interface {
		NodeAnnounced(id, capability string) bool
	})
	return ok && nodes.NodeAnnounced(machine, nodeproto.LocalLaunchers)
}

// localNodeOutdated: machine's node is connected and does not run local launchers. An offline one is not called old:
// what it runs is known when it is back, and asked again before anything starts there.
func (c *Component) localNodeOutdated(machine string) bool {
	nodes := c.host.PhysicalDeviceLayer()
	if nodes == nil {
		return false
	}
	d, ok := nodes.Summary(machine)
	return ok && d.Reachable && !c.localNodeAnnounced(machine)
}

// scopeNodeOutdated is ScopeReason's answer for a local launcher on a computer whose Persona is too old for it.
const scopeNodeOutdated = "err_scope_node_outdated"

// scopeRefusal is ScopeReason's answer key as the error a pick, a start or a pull gets.
func (c *Component) scopeRefusal(ctx context.Context, lang i18n.Lang, key string, l StoredLauncher, machine string) *rpc.Error {
	err := &rpc.Error{Code: scopeCode(key), Message: c.scopeText(ctx, lang, key, l, machine)}
	if key == scopeNodeOutdated {
		err.Data, _ = json.Marshal(map[string]string{"capability": nodeproto.LocalLaunchers, "delivered": "none"})
	}
	return err
}

func scopeCode(key string) string {
	if key == scopeNodeOutdated {
		return proto.CodeNodeOutdated
	}
	return proto.CodeLauncherOutOfScope
}

// LocalNodeRefused: err refuses a local launcher because the computer's Persona is too old for it. The user is asked to
// update it: no other launcher runs in its place.
func LocalNodeRefused(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeNodeOutdated {
		return false
	}
	var data struct {
		Capability string `json:"capability"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Capability == nodeproto.LocalLaunchers
}

// ScopeRefusalCode is the error code of LauncherScopeErr's refusal: the computer to update, or the provider's scope.
func ScopeRefusalCode(err error) string {
	if LocalNodeRefused(err) {
		return proto.CodeNodeOutdated
	}
	return "launcher_out_of_scope"
}

// checkLocal is Check for a local launcher: a name, Claude Code, and nothing that names a gateway or a credential.
// The model is optional (none passes no --model).
func (in LauncherInput) checkLocal() error {
	if in.Kind != "" && in.Kind != "launcher" || in.Agent != "" && in.Agent != "claude" || in.API != "" && in.API != "messages" {
		return i18n.Err("assistant-models_launchers.err_local_claude")
	}
	text := func(v *string) bool { return v != nil && strings.TrimSpace(*v) != "" }
	given := func(m map[string]*string) bool {
		for _, v := range m {
			if keyGiven(v) {
				return true
			}
		}
		return false
	}
	// Auth "api_key" is the default an app sends with every edit; it names nothing.
	if strings.TrimSpace(in.BaseURL) != "" || keyGiven(in.APIKey) || keyGiven(in.APIKeyReference) || in.Auth != "" && in.Auth != "api_key" ||
		given(in.MachineKeys) || given(in.MachineKeyReferences) || text(in.Headers) || text(in.Proxy) || text(in.NoProxy) ||
		text(in.RemoteBaseURL) || given(in.MachineBaseURLs) || text(in.ViaMachine) || in.Preset != "" {
		return i18n.Err("assistant-models_launchers.err_local_gateway")
	}
	if in.OwnService != nil && *in.OwnService != proto.OwnServiceUse {
		return i18n.Err("assistant-models_launchers.err_local_own_service")
	}
	if !managedLauncherName.MatchString(in.Name) || slices.Contains(ReservedLauncherNames, in.Name) {
		return i18n.Err("assistant-models_launchers.err_name")
	}
	if in.DisplayName != nil {
		if d := strings.TrimSpace(*in.DisplayName); utf8.RuneCountInString(d) > maxDisplayName || strings.IndexFunc(d, unicode.IsControl) >= 0 {
			return i18n.Err("assistant-models_launchers.err_display_name")
		}
	}
	if in.Program != nil && !validProgram(strings.TrimSpace(*in.Program)) {
		return i18n.Err("assistant-models_launchers.err_program")
	}
	if err := in.checkModelFields(); err != nil {
		return err
	}
	if err := in.CheckProvider(); err != nil {
		return err
	}
	for _, a := range in.Args {
		if !strings.HasPrefix(a, "-") {
			return i18n.Err("assistant-models_launchers.err_arg_dash", i18n.Args{"arg": strconv.Quote(a)})
		}
	}
	return nil
}

// localNameTaken says whether name is another's, for a new local launcher: it may stand in for a shell's or a PATH
// launcher of the same name (on the computers in its scope), and for nothing else. It reads the computers' raw lists:
// the views already leave out runtimes' launchers.
func localNameTaken(zshrc []ZshrcLaunchers, stored []StoredLauncher, name string) bool {
	return slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name }) ||
		slices.ContainsFunc(zshrc, func(m ZshrcLaunchers) bool {
			return slices.ContainsFunc(m.Launchers, func(l proto.Launcher) bool {
				source := cmp.Or(compat.Source(l.Source), "zshrc")
				// "persona" is a managed one the computer still lists: stored, above, says which there are.
				return l.Name == name && !MachineSource(source) && source != "persona"
			})
		})
}

// validProgram: one program, not a command line: a name on PATH, an absolute path (a Windows one too: the computer
// that runs it may be one) or a "~/" path. "" is claude.
func validProgram(p string) bool {
	if strings.ContainsAny(p, "\n\r\x00") {
		return false
	}
	drive := len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	return p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/") || drive || !strings.ContainsAny(p, `/\`)
}
