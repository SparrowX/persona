package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Launchers that are the computer's own CLI (#4406). Names here are made up: nothing decides by a name, so every rule
// runs under two unrelated ones.
var localNames = []string{"mycc", "alt-wrapper"}

// localDevs is a device layer that knows which computers are reachable and run local launchers.
type localDevs struct {
	DeviceLayer
	offline, old map[string]bool
}

func (d localDevs) Summary(id string) (devices.Summary, bool) {
	kind := "link"
	if id == "server" {
		kind = "local"
	}
	return devices.Summary{ID: id, Kind: kind, Reachable: !d.offline[id]}, id == "server" || id == "mac"
}

func (d localDevs) NodeAnnounced(id, capability string) bool {
	return !d.offline[id] && !d.old[id] && capability == nodeproto.LocalLaunchers
}

func (d localDevs) Canonical(id string) string   { return id }
func (d localDevs) Has(id string) bool           { return id == "server" || id == "mac" }
func (d localDevs) ConnectedAt(string) time.Time { return time.Time{} }
func (d localDevs) List() []devices.Summary      { return nil }

func setLocalDevs(f *serviceHost, d localDevs) {
	f.mu.Lock()
	f.devs = d
	f.mu.Unlock()
}

// localFixture is the assistant's computer and "mac", whose shells have a function of each name in localNames and a
// runtime's launcher of its own, both on a node that runs local launchers.
func localFixture(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.sessions["mac"] = nil
	f.catalogNodes = true
	var list []proto.Launcher
	for _, name := range localNames {
		list = append(list, proto.Launcher{Name: name, Agent: "claude"})
	}
	list = append(list, proto.Launcher{Name: "runtime-one", Source: "dsh"})
	f.zshrc = map[string][]proto.Launcher{"server": list, "mac": list}
	setLocalDevs(f, localDevs{})
	return newTestService(t, f), f
}

func savedLauncherView(t *testing.T, s *Component, method, path, body string) LauncherView {
	t.Helper()
	r := request(s, method, path, body)
	if r.Code != http.StatusOK {
		t.Fatalf("%s %s %s: %d %s", method, path, body, r.Code, r.Body)
	}
	var out struct {
		Launcher LauncherView `json:"launcher"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Launcher
}

func TestLocalLauncherSaveRules(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, _ := localFixture(t)
			refused := func(method, path, body string, code int) {
				t.Helper()
				if r := request(s, method, path, body); r.Code != code {
					t.Fatalf("%s %s: %d, want %d: %s", method, body, r.Code, code, r.Body)
				}
			}
			base := `"name":"` + name + `","local":true,"program":"` + name + `"`
			scoped := base + `,"share":"selected","scope_machines":["server"]`
			refused("POST", "/api/v1/launchers", `{`+base+`}`, 400) // the computers are not named
			refused("POST", "/api/v1/launchers", `{`+base+`,"scope_machines":["server"]}`, 400)
			refused("POST", "/api/v1/launchers", `{`+base+`,"share":"selected"}`, 400)
			refused("POST", "/api/v1/launchers", `{`+scoped+`,"own_service":"skip"}`, 400)
			for _, extra := range []string{`"base_url":"https://gw.example.com"`, `"api_key":"sk-test-000000000"`,
				`"api_key_reference":"ref"`, `"machine_keys":{"server":"sk-test-000000000"}`, `"machine_key_references":{"server":"ref"}`,
				`"headers":"X-A: b"`, `"auth":"bearer"`, `"proxy":"http://proxy.example.com"`, `"no_proxy":"example.com"`,
				`"remote_base_url":"https://gw.example.com"`, `"machine_base_urls":{"server":"https://gw.example.com"}`,
				`"via_machine":"server"`, `"preset":"example"`, `"kind":"api"`, `"agent":"codex"`, `"api":"responses"`,
				`"args":["run"]`, `"env":"NOT A LINE"`, `"subagent_model":"` + strings.Repeat("m", 201) + `"`,
				`"custom_model":"` + strings.Repeat("m", 201) + `"`, `"custom_model_description":"no name for it"`} {
				refused("POST", "/api/v1/launchers", `{`+scoped+`,`+extra+`}`, 400)
			}
			for _, program := range []string{"bin/tool", "./tool", "tool\\nrm", "a\\u0000b"} {
				refused("POST", "/api/v1/launchers", `{"name":"`+name+`","local":true,"share":"all","program":"`+program+`"}`, 400)
			}
			// A gateway launcher cannot take the shell launcher's name, and names no program.
			gateway := `"base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-000000000"`
			refused("POST", "/api/v1/launchers", `{"name":"`+name+`",`+gateway+`}`, 409)
			refused("POST", "/api/v1/launchers", `{"name":"plain",`+gateway+`,"program":"tool"}`, 400)
			refused("POST", "/api/v1/launchers", `{"name":"runtime-one","local":true,"share":"all"}`, 409)

			v := savedLauncherView(t, s, "POST", "/api/v1/launchers", `{`+scoped+`,"args":["--verbose"],"env":"A=1"}`)
			if !v.Local || v.Program != name || v.OwnService != proto.OwnServiceUse || v.BaseURL != "" || v.Model != "" || v.Pi {
				t.Fatalf("view: %+v", v)
			}
			refused("POST", "/api/v1/launchers", `{`+scoped+`}`, 409) // registered already

			// An app from before the fields edits it with what it sends for every launcher: they stay.
			path := "/api/v1/launchers/" + name
			old := `{"kind":"launcher","api":"messages","auth":"api_key","base_url":"","model":"m2","small_model":"","args":["--verbose"]}`
			v = savedLauncherView(t, s, "PUT", path, old)
			if !v.Local || v.Program != name || v.Model != "m2" || v.Auth != "" || !v.HasEnv || v.Share != ShareSelected {
				t.Fatalf("after an old app's edit: %+v", v)
			}
			refused("PUT", path, `{"local":false,`+gateway+`}`, 400)
			refused("PUT", path, `{"own_service":"skip"}`, 400)
			refused("PUT", path, `{`+gateway+`}`, 400)
			v = savedLauncherView(t, s, "PUT", path, `{"program":"~/bin/other","model":""}`)
			if v.Program != "~/bin/other" || !v.Local {
				t.Fatalf("new program: %+v", v)
			}
			stored := s.StoredLaunchers(t.Context())
			if i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name }); i < 0 || !stored[i].Local || stored[i].BaseURL != "" {
				t.Fatalf("stored: %+v", stored)
			}

			savedLauncherView(t, s, "POST", "/api/v1/launchers", `{"name":"plain",`+gateway+`}`)
			refused("PUT", "/api/v1/launchers/plain", `{"local":true}`, 400)
		})
	}
}

// A channel is a gateway: a local launcher is never folded into one, which would drop that it is one.
func TestLocalLauncherIsNotFoldedIntoAChannel(t *testing.T) {
	c := &StoredChannel{}
	l := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "mycc", Local: true}}
	if err := c.foldLauncher(l, proto.ChannelReplaceSlot{}, nil, nil); err == nil || !strings.Contains(err.Error(), "mycc") {
		t.Fatalf("folded: %v", err)
	}
}

func TestValidProgram(t *testing.T) {
	for program, want := range map[string]bool{"": true, "claude": true, "my-cc": true, "/opt/tools/cc": true, "~/bin/cc": true,
		`C:\Tools\cc.exe`: true, "../cc": false, "bin/cc": false, `bin\cc`: false, "a\nb": false, "a\x00b": false} {
		if validProgram(program) != want {
			t.Errorf("validProgram(%q) = %v", program, !want)
		}
	}
}

// localLaunchHost is the fake hub as launch resolution asks it.
type localLaunchHost struct{ *serviceHost }

func (localLaunchHost) AgentStartListTimeout() time.Duration { return time.Second }

// saveLocal registers name as this computer's CLI for the machine "server" only.
func saveLocal(t *testing.T, s *Component, name, more string) {
	t.Helper()
	savedLauncherView(t, s, "POST", "/api/v1/launchers",
		`{"name":"`+name+`","local":true,"program":"`+name+`","share":"selected","scope_machines":["server"]`+more+`}`)
}

func sources(list []proto.Launcher, name string) (out []string) {
	for _, l := range list {
		if l.Name == name {
			out = append(out, l.Source)
		}
	}
	return out
}

func TestLocalLauncherIsRegisteredOnlyInItsScope(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, _ := localFixture(t)
			ctx := t.Context()
			saveLocal(t, s, name, "")
			for machine, want := range map[string]string{"server": "persona", "mac": "zshrc"} {
				list, err := s.MachineLaunchers(ctx, machine)
				if err != nil {
					t.Fatal(err)
				}
				if got := sources(list, name); !slices.Equal(got, []string{want}) {
					t.Fatalf("%s lists %s as %v, want %s", machine, name, got, want)
				}
				if err := s.LauncherScopeErr(ctx, machine, name); err != nil {
					t.Fatalf("%s: %v", machine, err)
				}
				if !s.LauncherOn(ctx, machine, name) {
					t.Fatalf("%s should have %s", machine, name)
				}
			}
			if _, ok := s.ManagedOn(ctx, "mac", name); ok {
				t.Fatal("out of its scope the name is the computer's own")
			}
			var shown []string
			for _, v := range s.LauncherViews(ctx) {
				if v.Name == name {
					shown = append(shown, v.Source+":"+strings.Join(v.Machines, ","))
				}
			}
			if !slices.Equal(shown, []string{"persona:", "zshrc:mac"}) {
				t.Fatalf("views of %s: %v", name, shown)
			}
			for machine, want := range map[string]string{"": "persona", "server": "persona", "mac": "zshrc"} {
				if v := savedLauncherView(t, s, "GET", "/api/v1/launchers/"+name+"?machine="+machine, ""); v.Source != want {
					t.Fatalf("GET for %q: %s, want %s", machine, v.Source, want)
				}
			}

			stored, keys := s.StoredLaunchers(ctx), []MachineKey(nil)
			catalog, legacy, err := s.NodeLaunchersFor(ctx, stored, keys, "server")
			if err != nil || len(catalog) != 1 || len(legacy) != 1 || !catalog[0].Local || catalog[0].Program != name {
				t.Fatalf("server is told %+v / %+v (%v)", catalog, legacy, err)
			}
			if catalog, legacy, _ := s.NodeLaunchersFor(ctx, stored, keys, "mac"); len(catalog)+len(legacy) != 0 {
				t.Fatalf("mac is told %+v / %+v", catalog, legacy)
			}
			var re *rpc.Error
			if _, err := s.PullLauncher(ctx, "mac", []byte(`{"name":"`+name+`"}`)); !errors.As(err, &re) || re.Code != proto.CodeLauncherOutOfScope {
				t.Fatalf("mac pulls: %v", err)
			}
			if _, err := s.PullLauncher(ctx, "server", []byte(`{"name":"`+name+`"}`)); err != nil {
				t.Fatalf("server pulls: %v", err)
			}
		})
	}
}

// Nothing runs in the place of a local launcher whose computer needs an update: every way to pick or start it says so.
func TestLocalLauncherOnAnOutdatedComputer(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, f := localFixture(t)
			ctx := t.Context()
			saveLocal(t, s, name, "")
			f.hello.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{"server": {WaitSeconds: 1, Fallbacks: map[string][]string{name: {"claude"}}}}
			setLocalDevs(f, localDevs{old: map[string]bool{"server": true}})
			refused := func(what string, err error) {
				t.Helper()
				if !LocalNodeRefused(err) {
					t.Fatalf("%s: %v, want the computer to need an update", what, err)
				}
			}
			refused("start", s.LauncherScopeErr(ctx, "server", name))
			_, err := s.PullLauncher(ctx, "server", []byte(`{"name":"`+name+`"}`))
			refused("pull", err)
			if catalog, legacy, _ := s.NodeLaunchersFor(ctx, s.StoredLaunchers(ctx), nil, "server"); len(catalog)+len(legacy) != 0 {
				t.Fatalf("an old node is told %+v / %+v", catalog, legacy)
			}
			list, err := s.MachineLaunchers(ctx, "server")
			if err != nil || len(sources(list, name)) != 0 {
				t.Fatalf("lists %v (%v): neither it nor the computer's own by that name can start", sources(list, name), err)
			}
			explicit := s.ExplicitLauncherRefusal(ctx, "server", name)
			refused("explicit pick", explicit)
			if !StoredPickRefused(explicit) {
				t.Fatal("a stored pick keeps the code")
			}
			fit := s.MainChatFitState(ctx, "server", name, false)
			if fit.Fit != MainChatRefused {
				t.Fatalf("main chat fit %v", fit.Fit)
			}
			refused("main chat", fit.refusal)
			params := map[string]any{"launcher": name}
			_, err = s.FinishMainChatModel(ctx, "server", "assistant", params, false)
			refused("main chat with a recovery fallback", err)
			if params["launcher"] != name {
				t.Fatalf("switched to %v", params["launcher"])
			}
			refused("a carried launcher's send", s.CheckSendLauncherFit(ctx, "server", "", name, map[string]any{}, false, false, i18n.Lang("en")))
			s.host = localLaunchHost{f}
			_, _, err = s.ResolveLaunch(ctx, LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "server"}, DraftFn: launchadapt.DraftFromAgentStart,
				SpaceDefaults: &assistantwire.LaunchDefaultsInput{Launcher: name}})
			refused("a default launcher", err)

			for what, got := range map[string][]UnavailableLauncher{
				"main chat panel": s.mainChatUnavailable(ctx, "server", nil, nil, i18n.Lang("en")),
				"New Agent":       s.ownServiceSkipped(ctx, "server", nil, i18n.Lang("en")),
			} {
				if len(got) != 1 || got[0].Name != name || got[0].Code != proto.CodeNodeOutdated || !strings.Contains(got[0].Reason, "updated") {
					t.Fatalf("%s: %+v", what, got)
				}
			}
			// The other computer is not registered: its own launcher by that name is as before.
			if err := s.LauncherScopeErr(ctx, "mac", name); err != nil {
				t.Fatal(err)
			}

			// Offline, the computer is not called old: a start waits for it. Nothing is sent to it meanwhile.
			setLocalDevs(f, localDevs{offline: map[string]bool{"server": true}})
			if err := s.LauncherScopeErr(ctx, "server", name); err != nil {
				t.Fatalf("offline: %v", err)
			}
			if catalog, legacy, _ := s.NodeLaunchersFor(ctx, s.StoredLaunchers(ctx), nil, "server"); len(catalog)+len(legacy) != 0 {
				t.Fatalf("an offline node is told %+v / %+v", catalog, legacy)
			}
			// Back online on the old version: the queued start is refused then.
			setLocalDevs(f, localDevs{old: map[string]bool{"server": true}})
			refused("back online", s.LauncherScopeErr(ctx, "server", name))
		})
	}
}

// Registering the computer's own CLI changes no switch: from and to it, a conversation moves as it did with the
// computer's launcher by that name, and it keeps no private profile (#4406).
func TestLocalLauncherSwitchesAsAShellLauncher(t *testing.T) {
	for _, name := range localNames {
		for _, share := range []string{"all", "selected"} {
			t.Run(name+"/"+share, func(t *testing.T) {
				s, f := localFixture(t)
				ctx := t.Context()
				for _, machine := range []string{"server", "mac"} {
					f.zshrc[machine] = append(f.zshrc[machine], proto.Launcher{Name: "claude", Agent: "claude"})
				}
				savedLauncherView(t, s, "POST", "/api/v1/launchers",
					`{"name":"gw","base_url":"https://gateway.example.com","api_key":"sk-test-000000000","model":"claude-sonnet-4-5","share":"all"}`)
				other := localNames[1]
				if name == other {
					other = localNames[0]
				}
				levels := func() (out []string) {
					d := s.ExecDecl(ctx)
					for _, machine := range []string{"server", "mac"} {
						for _, target := range []string{"claude", other, "gw"} {
							for _, p := range [][2]string{{name, target}, {target, name}} {
								before, after := ConversationExecution{Machine: machine, Launcher: p[0]}, ConversationExecution{Machine: machine, Launcher: p[1]}
								out = append(out, fmt.Sprintf("%s %s>%s %s %v", machine, p[0], p[1], d.ClassifySwitch(before, after),
									s.LeavesPrivateProfile(ctx, ModelPick{Launcher: p[0]}, ModelPick{Launcher: p[1]})))
							}
						}
					}
					return out
				}
				was := levels()
				scope := `"share":"all"`
				if share == "selected" {
					scope = `"share":"selected","scope_machines":["server"]`
				}
				savedLauncherView(t, s, "POST", "/api/v1/launchers",
					`{"name":"`+name+`","local":true,"model":"vendor/registered",`+scope+`}`)
				if now := levels(); !slices.Equal(now, was) {
					t.Fatalf("switches changed:\n%s\nwas:\n%s", strings.Join(now, "\n"), strings.Join(was, "\n"))
				}
				d := s.ExecDecl(ctx)
				i := slices.IndexFunc(d.Aliases, func(a ExecAlias) bool { return a.Name == name })
				if i < 0 || d.Aliases[i].Spec.Channel != proto.ShellChannel(name) || d.Aliases[i].Spec.Model != "" ||
					d.Channels[proto.ShellChannel(name)].Kind != proto.ChannelExternalShell {
					t.Fatalf("declared as %+v", d.Aliases)
				}
			})
		}
	}
}

// A computer with no claude of its own runs the registered one: its channel and runtime are ready there.
func TestLocalLauncherMakesClaudeReady(t *testing.T) {
	name := localNames[0]
	s, f := localFixture(t)
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "runtime-one", Source: "dsh"}}, "mac": {{Name: "runtime-one", Source: "dsh"}}}
	saveLocal(t, s, name, "")
	d := s.ExecDecl(t.Context())
	for machine, want := range map[string]bool{"server": true, "mac": false} {
		mr := d.Machines[machine]
		if got := slices.Contains(mr.Channels, proto.ShellChannel(name)) && slices.Contains(mr.Runtimes, "claude"); got != want {
			t.Fatalf("%s: channels %v runtimes %v", machine, mr.Channels, mr.Runtimes)
		}
	}
}

// Only the computers a local launcher is registered for are left to its owner: elsewhere the name is the computer's
// own shell launcher, repaired as before.
func TestLocalLauncherIsNotRepaired(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, _ := localFixture(t)
			savedLauncherView(t, s, "POST", "/api/v1/launchers", `{"name":"`+name+`","local":true,"share":"selected","scope_machines":["server"]}`)
			ctx := t.Context()
			s.health.Mu.Lock()
			s.HealthLoadLocked(ctx)
			for _, m := range []string{"server", "mac"} {
				s.health.Recs[HealthKey(m, name)] = &LauncherHealth{Machine: m, Launcher: name, Agent: "claude",
					State: HealthFailing, Kind: ErrKindCLIOutdated, Fails: 3, CheckedAt: time.Now()}
			}
			s.health.Mu.Unlock()
			// With no repair agent configured, a launcher a round takes ends blocked.
			for m, want := range map[string]string{"server": HealthFailing, "mac": HealthBlocked} {
				d, ok := s.host.Device(ctx, m)
				if !ok {
					t.Fatalf("no computer %s", m)
				}
				s.RepairMachine(ctx, d, HealthConfig{}, []string{name})
				if r, ok := s.LauncherHealth(ctx, m, name); !ok || r.State != want {
					t.Fatalf("%s: %+v, want %s", m, r, want)
				}
			}
		})
	}
}

// Test names the model to the local launcher's node, which compares it with the one that answered; nothing reaches a
// gateway for it directly, and its model list is asked on the computer wanted.
func TestLocalLauncherIsTestedOnItsComputer(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, f := localFixture(t)
			var mu sync.Mutex
			checked := map[string]any{}
			f.answerNode(assistantwire.DeviceLaunchersCheck, func(device string, params json.RawMessage) (any, error) {
				var p struct {
					Model string `json:"model"`
				}
				_ = json.Unmarshal(params, &p)
				mu.Lock()
				checked[device] = p.Model
				mu.Unlock()
				return proto.LauncherCheck{OK: true, Agent: "claude"}, nil
			})
			f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
				return proto.LauncherModels{Agent: "claude"}, nil
			})
			savedLauncherView(t, s, "POST", "/api/v1/launchers",
				`{"name":"`+name+`","local":true,"model":"m-registered","share":"selected","scope_machines":["server"]}`)
			for _, m := range []string{"server", "mac"} {
				if r := request(s, "POST", "/api/v1/launchers/"+name+"/check?machine="+m, ""); r.Code != http.StatusOK {
					t.Fatalf("check on %s: %d %s", m, r.Code, r.Body)
				}
				r := request(s, "GET", "/api/v1/model-config/providers/launcher."+name+"/models?machine="+m, "")
				if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"machine":"`+m+`"`) {
					t.Fatalf("models on %s: %d %s", m, r.Code, r.Body)
				}
			}
			if checked["server"] != "m-registered" || checked["mac"] != "" {
				t.Fatalf("models named to the check: %v", checked)
			}

			_, err := s.ProbeTarget(t.Context(), ProbeInput{Name: name, Auth: ProbeAuthAuto})
			var msg *i18n.Message
			if !errors.As(err, &msg) || msg.Key != "assistant-models_probe.err_local" {
				t.Fatalf("probe: %v", err)
			}
			if quotas := s.LauncherQuotas(t.Context(), i18n.En); len(quotas) != 0 {
				t.Fatalf("quotas: %+v", quotas)
			}
			if i := slices.IndexFunc(s.StoredLaunchers(t.Context()), func(l StoredLauncher) bool { return l.Name == name }); i < 0 ||
				canSyncGatewayModels(s.StoredLaunchers(t.Context())[i]) {
				t.Fatalf("gateway models are synced for %s", name)
			}
		})
	}
}

// A local launcher has no gateway to call: a background use answers through its CLI, on a computer it is registered
// for. Elsewhere the name is that computer's own launcher.
func TestLocalLauncherAnswersBackgroundUsesByItsCLI(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, f := localFixture(t)
			ctx := t.Context()
			binding := assistantwire.ModelBinding{Provider: "launcher." + name}
			use := ModelPurpose{ID: "fixture.use", Kind: "api", MachineID: "server"}
			row := ModelProvider{ID: binding.Provider, Kind: "launcher", Source: "persona", Agent: "claude"}
			usable := func() bool { return s.ModelProviderCompatible(use, row, s.StoredLaunchers(ctx)) }
			run := func() {
				t.Helper()
				cfg, err := s.ApiConfig(ctx, binding)
				if err != nil || cfg.RunLauncher != name || cfg.ViaMachine != "server" || !cfg.Configured() {
					t.Fatalf("background use: %+v, %v", cfg, err)
				}
			}
			saveLocal(t, s, name, "")
			run()
			if !usable() {
				t.Fatal("not offered on its computer")
			}
			setLocalDevs(f, localDevs{old: map[string]bool{"server": true}})
			if usable() {
				t.Fatal("offered on a computer too old to run it")
			}
			// Its node was never told of the registration and would run its own launcher of the name: no connection
			// is handed out, so no model.run is sent.
			if cfg, err := s.ApiConfig(ctx, binding); !LocalNodeRefused(err) {
				t.Fatalf("background use on an outdated computer: %+v, %v", cfg, err)
			}
			setLocalDevs(f, localDevs{offline: map[string]bool{"server": true}})
			if _, err := s.ApiConfig(ctx, binding); LocalNodeRefused(err) {
				t.Fatalf("offline is not old: %v", err)
			}
			setLocalDevs(f, localDevs{})
			savedLauncherView(t, s, "PUT", "/api/v1/launchers/"+name, `{"name":"`+name+`","scope_machines":["mac"],"share":"selected"}`)
			run() // the assistant's computer has its own launcher of the name
			f.zshrc["server"] = nil
			_ = s.ZshrcLaunchers(ctx, true)
			if cfg, err := s.ApiConfig(ctx, binding); err == nil {
				t.Fatalf("ran a launcher the computer does not have: %+v", cfg)
			}
		})
	}
}

// The meeting room takes Claude Code only: a record registered on another computer says nothing of this computer's
// launcher of the name.
func TestLocalLauncherElsewhereDoesNotDescribeThisComputers(t *testing.T) {
	s, _ := localFixture(t)
	name := localNames[0]
	saveLocal(t, s, name, "")
	other := assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: name, Agent: "codex"}}
	room := ModelPurpose{ID: kb.PurposeMeetingRoom, Kind: "launcher", MachineID: "mac"}
	if s.ModelLauncherCompatible(room, other, s.StoredLaunchers(t.Context())) {
		t.Fatal("another computer's codex launcher was taken for Claude Code")
	}
}

// A local registration on one computer says nothing of the launcher of that name on another: it is still discovered
// there, can be allowed there, and keeps its own default model.
func TestLocalLauncherLeavesOtherComputersOfTheName(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, _ := localFixture(t)
			ctx := t.Context()
			saveLocal(t, s, name, `,"model":"opus","models":[{"id":"fixture-model"},{"id":"fixture-second"}]`)

			listed := func(machine string) bool {
				return slices.ContainsFunc(s.DiscoveredToolsView(ctx, machine).Tools, func(v proto.DiscoveredToolView) bool { return v.Launcher == name })
			}
			if !listed("mac") || listed("server") {
				t.Fatalf("discovered: mac %v, server %v, want true, false", listed("mac"), listed("server"))
			}
			raw := json.RawMessage(`{"machine":"mac","launcher":"` + name + `","enabled":false}`)
			if _, err := s.PrepareDiscoveredOptInSetting(ctx, raw); err != nil {
				t.Fatalf("switching off mac's own launcher: %v", err)
			}

			if !s.managedChannelOffersModel(ctx, "server", name, "fixture-model") || s.managedChannelOffersModel(ctx, "mac", name, "fixture-model") {
				t.Fatal("the registered models were offered for another computer's launcher")
			}
			if !s.IsMultiModelQuotaLauncher(ctx, "server", name, "claude") || s.IsMultiModelQuotaLauncher(ctx, "mac", name, "claude") {
				t.Fatal("the registered models made another computer's launcher a multi-model one")
			}

			if err := s.SaveModelRecord(ctx, "assistant", 0, assistantwire.ModelBinding{Provider: "launcher." + name}); err != nil {
				t.Fatal(err)
			}
			for machine, want := range map[string]string{"server": "opus", "mac": "glm-5"} {
				r := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+machine+"/launchers?purpose=assistant", nil)
				r.SetPathValue("mid", machine)
				picker := []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: name, Agent: "claude", Model: "glm-5"}}}
				if machine == "server" {
					picker[0].Source = "persona"
				}
				if got := s.PickerDefault(ctx, r, picker); got["model"] != want {
					t.Fatalf("%s: picker default %v, want model %s", machine, got, want)
				}
			}
		})
	}
}

// An app keys a launcher by its name, and hiding one deletes by name: what a client is shown holds a registered name
// once, the registration. The list gives the other computers' own launcher of it too when asked.
func TestLocalLauncherShowsARegisteredNameOnce(t *testing.T) {
	name := localNames[0]
	s, _ := localFixture(t)
	get := func(path string, out any) {
		t.Helper()
		r := request(s, "GET", path, "")
		if r.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body)
		}
		if err := json.Unmarshal(r.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	list := func(query string) (named []string) {
		t.Helper()
		var out struct {
			Launchers []LauncherView `json:"launchers"`
		}
		get("/api/v1/launchers"+query, &out)
		for _, v := range out.Launchers {
			if v.Name == name {
				named = append(named, v.Source)
			}
		}
		return named
	}
	if plain, asked := list(""), list("?same_name=1"); !slices.Equal(plain, []string{"zshrc"}) || !slices.Equal(asked, plain) {
		t.Fatalf("without a registration: %v / %v", plain, asked)
	}
	savedLauncherView(t, s, "POST", "/api/v1/launchers", `{"name":"`+name+`","local":true,"share":"selected","scope_machines":["mac"]}`)
	if got := list(""); !slices.Equal(got, []string{"persona"}) {
		t.Fatalf("list: %v", got)
	}
	if got := list("?same_name=1"); !slices.Equal(got, []string{"persona", "zshrc"}) {
		t.Fatalf("list with same_name: %v", got)
	}
	id := "launcher." + name
	for _, path := range []string{"/api/v1/model-config", "/api/v1/model-config?view=inheritance",
		"/api/v1/model-config/purposes/kb", "/api/v1/model-config/catalog"} {
		var out struct {
			Providers []struct {
				ID string `json:"id"`
			} `json:"providers"`
			Purposes []struct {
				ProviderIDs []string `json:"provider_ids"`
			} `json:"purposes"`
			Purpose struct {
				ProviderIDs []string `json:"provider_ids"`
			} `json:"purpose"`
		}
		get(path, &out)
		rows := 0
		for _, p := range out.Providers {
			if p.ID == id {
				rows++
			}
		}
		if rows != 1 {
			t.Fatalf("%s: %d providers %s", path, rows, id)
		}
		offered := [][]string{out.Purpose.ProviderIDs}
		for _, p := range out.Purposes {
			offered = append(offered, p.ProviderIDs)
		}
		for _, ids := range offered {
			if i := slices.Index(ids, id); i >= 0 && slices.Contains(ids[i+1:], id) {
				t.Fatalf("%s: offered twice in %v", path, ids)
			}
		}
	}
}

// "Test" with no computer named runs the registration, not another computer's own launcher of the name.
func TestLocalLauncherTestWithoutAComputerRunsWhereItIsRegistered(t *testing.T) {
	name := localNames[0]
	for _, c := range []struct {
		what, scope, ran string
		offline          bool
	}{
		{what: "the assistant's computer is registered", scope: `"share":"all"`, ran: "server/" + name},
		{what: "another computer is", scope: `"share":"selected","scope_machines":["mac"]`, ran: "mac/" + name},
		{what: "none that is online", scope: `"share":"selected","scope_machines":["mac"]`, offline: true},
	} {
		t.Run(c.what, func(t *testing.T) {
			s, f := localFixture(t)
			savedLauncherView(t, s, "POST", "/api/v1/launchers", `{"name":"`+name+`","local":true,`+c.scope+`}`)
			f.mu.Lock()
			if c.offline {
				f.devices = []assistantwire.Device{{ID: "server", Online: true, Reachable: true}, {ID: "mac"}}
			}
			f.checked = nil
			f.mu.Unlock()
			r := request(s, "POST", "/api/v1/launchers/"+name+"/check", "")
			f.mu.Lock()
			defer f.mu.Unlock()
			if c.offline {
				if r.Code != http.StatusBadRequest || len(f.checked) != 0 {
					t.Fatalf("%d %s, checked %v", r.Code, r.Body, f.checked)
				}
				return
			}
			if r.Code != http.StatusOK || !slices.Equal(f.checked, []string{c.ran}) {
				t.Fatalf("%d %s, checked %v", r.Code, r.Body, f.checked)
			}
		})
	}
}

// purposeView sets purpose to the launcher of name when asked to, and returns what the settings page reads of it.
func purposeView(t *testing.T, s *Component, purpose, set string) ModelPurpose {
	t.Helper()
	path := "/api/v1/model-config/purposes/" + purpose
	if set != "" {
		if r := request(s, "PATCH", path, `{"provider":"launcher.`+set+`","revision":0}`); r.Code != http.StatusOK {
			t.Fatalf("set %s: %d %s", purpose, r.Code, r.Body)
		}
	}
	r := request(s, "GET", path, "")
	var out struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || r.Code != http.StatusOK {
		t.Fatalf("%s: %d %s (%v)", purpose, r.Code, r.Body, err)
	}
	return out.Purpose
}

// A background use on a computer too old for its local launcher says to update it, not that the provider is missing.
func TestLocalLauncherPurposeStatusOnAnOutdatedComputer(t *testing.T) {
	name := localNames[0]
	s, f := localFixture(t)
	saveLocal(t, s, name, "")
	if got := purposeView(t, s, "kb", name); got.Status != ModelUnverified {
		t.Fatalf("status %q", got.Status)
	}
	setLocalDevs(f, localDevs{old: map[string]bool{"server": true}})
	want := s.purposeScopeStatus(t.Context(), s.RequestCtxLang(t.Context()), "launcher."+name, "server")
	if got := purposeView(t, s, "kb", ""); want == "" || got.Status != want {
		t.Fatalf("status %q, want %q", got.Status, want)
	}
}

// A registration for another computer says nothing of the model this computer's launcher of the name runs.
func TestLocalLauncherElsewhereLendsNoModelToAPurpose(t *testing.T) {
	name := localNames[0]
	s, _ := localFixture(t)
	savedLauncherView(t, s, "POST", "/api/v1/launchers",
		`{"name":"`+name+`","local":true,"model":"registered-model","share":"selected","scope_machines":["mac"]}`)
	got := purposeView(t, s, "kb", name)
	efforts := 0
	for _, f := range got.Fields {
		if f == "effort" {
			efforts++
		}
	}
	if got.Effective.Provider != "launcher."+name || got.Effective.Model != "" || efforts > 1 {
		t.Fatalf("effective %+v, fields %v", got.Effective, got.Fields)
	}
}

// Where the registration applies, or with no registration at all, a purpose shows the provider's model as before.
func TestPurposeShowsItsProviderModel(t *testing.T) {
	name := localNames[0]
	for what, body := range map[string]string{
		"a local launcher registered here": `{"name":"` + name + `","local":true,"model":"registered-model","share":"all"}`,
		"no local registration":            "",
	} {
		t.Run(what, func(t *testing.T) {
			s, f := localFixture(t)
			own := []proto.Launcher{{Name: name, Agent: "claude", Model: "registered-model"}}
			f.zshrc["server"], f.zshrc["mac"] = own, own
			if body != "" {
				savedLauncherView(t, s, "POST", "/api/v1/launchers", body)
			}
			if got := purposeView(t, s, "kb", name); got.Effective.Model != "registered-model" {
				t.Fatalf("effective %+v", got.Effective)
			}
		})
	}
}
