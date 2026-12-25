package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeCacheSettingsPort struct {
	written int
}

func (p *fakeCacheSettingsPort) SettingsArgIndex(argv []string) (string, int) {
	for i := len(argv) - 1; i >= 0; i-- {
		if strings.HasPrefix(argv[i], "--settings=") {
			return strings.TrimPrefix(argv[i], "--settings="), i
		}
		if argv[i] == "--settings" && i+1 < len(argv) {
			return argv[i+1], i + 1
		}
	}
	return "", -1
}

func (p *fakeCacheSettingsPort) ReadSettings(arg string) (CacheSettingsDoc, error) {
	b, err := os.ReadFile(arg)
	if err != nil {
		return nil, err
	}
	return ParseCacheSettings(b)
}

func (p *fakeCacheSettingsPort) WriteModelSettings(dir, kind string, out []byte) (string, error) {
	p.written++
	settingsDir := filepath.Join(dir, "launcher-settings")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(settingsDir, fmt.Sprintf("%s-%d.json", kind, p.written))
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func (p *fakeCacheSettingsPort) AddNoProxy(ours string, lookup func(string) string) (string, string) {
	return modelswitch.AddNoProxy(ours, lookup)
}

func (p *fakeCacheSettingsPort) MergeNoProxy(a, b string) string {
	return modelswitch.MergeNoProxy(a, b)
}

func TestApplyCacheProxyNoProxyForManagedLaunch(t *testing.T) {
	nodeDir := t.TempDir()
	port := &fakeCacheSettingsPort{}
	write := func(t *testing.T, name string, env map[string]any) string {
		t.Helper()
		b, err := json.Marshal(map[string]any{"env": env})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(nodeDir, "launcher-settings")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	envVal := func(env []string, key string) string {
		for _, kv := range env {
			if k, v, ok := strings.Cut(kv, "="); ok && k == key {
				return v
			}
		}
		return ""
	}
	readEnv := func(t *testing.T, path string) map[string]any {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Env map[string]any `json:"env"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Env
	}

	providerClear := []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"}
	proxyClear := []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"}

	t.Run("own proxy with empty NO_PROXY adds loopback to process env and ignores shell wildcard", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-own.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost",
			"no_proxy":           "127.0.0.1,localhost",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"HTTP_PROXY=http://proxy.example:3128", "NO_PROXY=", "no_proxy="}
		clear := append(slices.Clone(providerClear), proxyClear...)
		gotArgv, gotEnv, err := ApplyCacheProxyNoProxy(port, argv, env, clear, nil, nodeDir, func(string) string { return "*" })
		if err != nil {
			t.Fatal(err)
		}
		if envVal(gotEnv, "NO_PROXY") != "127.0.0.1,localhost" || envVal(gotEnv, "no_proxy") != "127.0.0.1,localhost" {
			t.Fatalf("process env NO_PROXY=%q no_proxy=%q", envVal(gotEnv, "NO_PROXY"), envVal(gotEnv, "no_proxy"))
		}
		gotSettings, _ := port.SettingsArgIndex(gotArgv)
		if gotSettings != settingsPath {
			t.Fatalf("settings rewritten unexpectedly: %q", gotSettings)
		}
	})

	t.Run("following proxy preserves shell-only NO_PROXY in process env and settings", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-follow.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost,gw.example.com",
			"no_proxy":           "127.0.0.1,localhost,gw.example.com",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"NO_PROXY=gw.example.com,.zshrc.example", "no_proxy=gw.example.com,.zshrc.example"}
		clear := append(slices.Clone(providerClear), "NO_PROXY", "no_proxy")
		gotArgv, gotEnv, err := ApplyCacheProxyNoProxy(port, argv, env, clear, map[string]string{}, nodeDir, func(k string) string {
			if k == "NO_PROXY" {
				return ".zshrc.example"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "127.0.0.1,localhost,gw.example.com,.zshrc.example"
		if envVal(gotEnv, "NO_PROXY") != want || envVal(gotEnv, "no_proxy") != want {
			t.Fatalf("process env NO_PROXY=%q no_proxy=%q, want %q", envVal(gotEnv, "NO_PROXY"), envVal(gotEnv, "no_proxy"), want)
		}
		gotSettings, _ := port.SettingsArgIndex(gotArgv)
		uenv := readEnv(t, gotSettings)
		if uenv["NO_PROXY"] != want || uenv["no_proxy"] != want {
			t.Fatalf("updated settings NO_PROXY=%q no_proxy=%q, want %q", uenv["NO_PROXY"], uenv["no_proxy"], want)
		}
	})

	t.Run("inherit without own NoProxy does not overwrite user settings with shell wildcard", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-user.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost,.user.example",
			"no_proxy":           "127.0.0.1,localhost,.user.example",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"NO_PROXY=*"}
		gotArgv, _, err := ApplyCacheProxyNoProxy(port, argv, env, providerClear, nil, nodeDir, func(string) string { return "*" })
		if err != nil {
			t.Fatal(err)
		}
		gotSettings, _ := port.SettingsArgIndex(gotArgv)
		if gotSettings != settingsPath {
			t.Fatalf("user settings NO_PROXY overwritten by shell wildcard: %q", gotSettings)
		}
	})

	t.Run("non-loopback base URL leaves argv and env unchanged", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-remote.json", map[string]any{
			"ANTHROPIC_BASE_URL": "https://gateway.example/anthropic",
		})
		argv := []string{"claude", "--settings=" + settingsPath}
		env := []string{"HTTP_PROXY=http://proxy.example:3128"}
		gotArgv, gotEnv, err := ApplyCacheProxyNoProxy(port, argv, env, nil, nil, nodeDir, func(string) string { return ".corp.example" })
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotArgv, argv) || !slices.Equal(gotEnv, env) {
			t.Fatalf("non-loopback settings modified: argv=%v env=%v", gotArgv, gotEnv)
		}
	})
}

func TestCacheWarmProxyFuncAndEnvLayers(t *testing.T) {
	resolveURL := func(t *testing.T, env map[string]string, target string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := CacheWarmProxyFunc(env)(req)
		if err != nil {
			t.Fatalf("proxy func error for %s: %v", target, err)
		}
		if u == nil {
			return ""
		}
		return u.String()
	}

	if !IsLoopbackBaseURL("http://127.0.0.1:43210/abc") || !IsLoopbackBaseURL("http://localhost:8080") || !IsLoopbackBaseURL("http://[::1]:8080") {
		t.Fatal("expected plain-HTTP loopback URLs to be recognized")
	}
	if IsLoopbackBaseURL("https://127.0.0.1:43210") || IsLoopbackBaseURL("http://gateway.example") || IsLoopbackBaseURL("://bad") {
		t.Fatal("unexpected loopback match")
	}

	m := EnvListToMap([]string{"HTTP_PROXY=http://first:1", "INVALID", "HTTP_PROXY=http://second:2", "NO_PROXY=a,b"})
	if m["HTTP_PROXY"] != "http://second:2" || m["NO_PROXY"] != "a,b" || len(m) != 2 {
		t.Fatalf("EnvListToMap=%v", m)
	}

	resolved := ResolveProxyEnvFromLayers(
		[]map[string]string{nil, {"HTTPS_PROXY": ""}, {"HTTP_PROXY": "http://layer:8080"}},
		map[string]string{"HTTPS_PROXY": "http://base:8080", "ALL_PROXY": "socks5://base:1080"},
		ProxyEnvKeys(),
	)
	if resolved["HTTPS_PROXY"] != "" || resolved["HTTP_PROXY"] != "http://layer:8080" || resolved["ALL_PROXY"] != "socks5://base:1080" {
		t.Fatalf("ResolveProxyEnvFromLayers=%v", resolved)
	}

	// Lower-case spellings win over upper-case, ALL_PROXY acts as fallback, and NO_PROXY bypasses both.
	env := map[string]string{
		"HTTP_PROXY": "http://upper:8080",
		"http_proxy": "http://lower:8080",
		"ALL_PROXY":  "socks5://fallback:1080",
		"NO_PROXY":   "direct.example",
	}
	if got := resolveURL(t, env, "http://gateway.example/v1/messages"); got != "http://lower:8080" {
		t.Fatalf("lowercase http_proxy = %q, want http://lower:8080", got)
	}
	if got := resolveURL(t, env, "https://gateway.example/v1/messages"); got != "socks5://fallback:1080" {
		t.Fatalf("ALL_PROXY fallback = %q, want socks5://fallback:1080", got)
	}
	if got := resolveURL(t, env, "https://direct.example/v1/messages"); got != "" {
		t.Fatalf("NO_PROXY bypass = %q, want direct", got)
	}

	// Unmanaged launcher precedence: settings.json wins over probe Env, and probe Unset drops shell HTTPS_PROXY.
	home := t.TempDir()
	profile := filepath.Join(home, ".claude")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"env":{"http_proxy":"http://settings-proxy.example:8080"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pv := NewProbeView(
		map[string]string{"http_proxy": "http://probe-proxy.example:8080"},
		map[string]string{"HTTPS_PROXY": "http://shell-proxy.example:8080"},
		[]string{"HTTPS_PROXY"},
	)
	deps := &fakeCacheWarmDeps{home: home}
	got := ClaudeEffectiveProxyEnv(deps, "custom", t.TempDir(), "", profile, NewCompaction(profile, "https://gateway.example", true, "", &pv))
	if u := resolveURL(t, got, "http://gateway.example/v1/messages"); u != "http://settings-proxy.example:8080" {
		t.Fatalf("settings http_proxy = %q", u)
	}
	if u := resolveURL(t, got, "https://gateway.example/v1/messages"); u != "" {
		t.Fatalf("unset HTTPS_PROXY = %q, want direct", u)
	}
}

func TestCacheWarmBreakerCooldownAndIsolation(t *testing.T) {
	var b CacheWarmBreaker
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.SetNow(func() time.Time { return now })

	const launcher = "gateway"
	const upstream = "https://upstream.example/private-provider-path"
	route := NewWarmRoute(launcher, upstream)
	const stamp = "stamp-v1"

	var opened atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if b.Trip(route, stamp) {
				opened.Add(1)
			}
		})
	}
	wg.Wait()
	if opened.Load() != 1 || !b.Bypassed(route, stamp) {
		t.Fatalf("concurrent trips opened %d cooldowns", opened.Load())
	}
	for _, other := range []WarmRoute{NewWarmRoute("other", upstream), NewWarmRoute(launcher, "https://other.example")} {
		if b.Bypassed(other, stamp) {
			t.Fatal("cooldown affected another launcher or upstream")
		}
	}

	// Active cooldown must neither extend nor expire 1ns early.
	now = now.Add(CacheWarmCooldown - time.Nanosecond)
	if b.Trip(route, stamp) || !b.Bypassed(route, stamp) {
		t.Fatal("active cooldown was extended or expired early")
	}
	// At exact cooldown boundary, it expires and allows a fresh trip.
	now = now.Add(time.Nanosecond)
	if b.Bypassed(route, stamp) || !b.Trip(route, stamp) {
		t.Fatal("cooldown did not expire and allow a new trip")
	}
	// Updated launcher settings stamp does not inherit a stale cooldown; late trips on older revisions do not displace it.
	const newStamp = "stamp-v2"
	if b.Bypassed(route, newStamp) || !b.Trip(route, newStamp) {
		t.Fatal("updated launcher settings inherited a stale cooldown")
	}
	if !b.Trip(route, "older launcher revision") || !b.Bypassed(route, newStamp) {
		t.Fatal("a late trip from another launcher revision displaced the current cooldown")
	}
	// Disabling clears all active cooldowns and blocks new trips until re-enabled.
	if !b.SetEnabled(false) {
		t.Fatal("SetEnabled(false) should report transition to disabled")
	}
	if b.Bypassed(route, newStamp) || b.Trip(route, newStamp) {
		t.Fatal("disabled breaker retained or opened a cooldown")
	}
	if b.SetEnabled(true) {
		t.Fatal("SetEnabled(true) should not report becameDisabled")
	}
	if b.Bypassed(route, newStamp) || !b.Trip(route, newStamp) {
		t.Fatal("re-enabled breaker retained stale cooldown or blocked new trip")
	}
}

type fakeWarmStore struct {
	mu      sync.Mutex
	breaker CacheWarmBreaker
}

func (s *fakeWarmStore) Lock()                         { s.mu.Lock() }
func (s *fakeWarmStore) Unlock()                       { s.mu.Unlock() }
func (s *fakeWarmStore) Now() time.Time                { return s.breaker.Now() }
func (s *fakeWarmStore) PruneBreakers(now time.Time)   { s.breaker.Prune(now) }
func (s *fakeWarmStore) Entries() map[string]WarmEntry { return nil }
func (s *fakeWarmStore) Entry(string) WarmEntry        { return nil }
func (s *fakeWarmStore) FinishCheck(string, WarmEntry) {}
func (s *fakeWarmStore) SetEnabled(enabled bool)       { s.breaker.SetEnabled(enabled) }
func (s *fakeWarmStore) Bypassed(r WarmRoute, st string) bool {
	return s.breaker.Bypassed(r, st)
}
func (s *fakeWarmStore) RetireEntry(string, WarmEntry) {}

type fakeWarmRuntime struct {
	agent           string
	localCompaction bool
	assistantEnv    bool
}

func (r fakeWarmRuntime) Agent() string              { return r.agent }
func (r fakeWarmRuntime) LocalCompaction() bool      { return r.localCompaction }
func (r fakeWarmRuntime) AssistantEnvironment() bool { return r.assistantEnv }

type fakeAgyChannel struct {
	authMode string
	env      map[string]string
	rev      string
}

func (c *fakeAgyChannel) AuthMode() string             { return c.authMode }
func (c *fakeAgyChannel) Env() map[string]string       { return c.env }
func (c *fakeAgyChannel) SetEnv(env map[string]string) { c.env = env }
func (c *fakeAgyChannel) SetRev(rev string)            { c.rev = rev }

type fakeCacheWarmDeps struct {
	home       string
	store      fakeWarmStore
	managed    map[string]proto.ManagedLauncher
	agents     map[string]string
	runtimes   map[string]WarmRuntime
	agyChannel AgyChannel
	stamp      string
	logs       []string

	mu            sync.Mutex
	proc          Proc
	subagent      bool
	rememberedErr string
	stopped       int
}

func (d *fakeCacheWarmDeps) Home() string { return d.home }
func (d *fakeCacheWarmDeps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	l, ok := d.managed[name]
	return l, ok
}
func (d *fakeCacheWarmDeps) ProviderEnv(proto.ManagedLauncher, string, string, bool) map[string]string {
	return nil
}
func (d *fakeCacheWarmDeps) DefaultClaudeDir() string { return filepath.Join(d.home, ".claude") }
func (d *fakeCacheWarmDeps) KeptProbe(context.Context, string) (ProbeView, error) {
	return ProbeView{}, nil
}
func (d *fakeCacheWarmDeps) ManagedEnv(proto.ManagedLauncher) []string  { return nil }
func (d *fakeCacheWarmDeps) EnvClearFor(proto.ManagedLauncher) []string { return nil }
func (d *fakeCacheWarmDeps) MergesNoProxy(proto.ManagedLauncher) bool   { return false }
func (d *fakeCacheWarmDeps) UserNoProxy(proto.ManagedLauncher, string) map[string]string {
	return nil
}
func (d *fakeCacheWarmDeps) WithInheritedNoProxy(own []string, _ func(string) string) []string {
	return own
}
func (d *fakeCacheWarmDeps) EnvList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
func (d *fakeCacheWarmDeps) WithoutEnv(list, _ []string) []string { return list }
func (d *fakeCacheWarmDeps) ReadSettingsEnvMap(arg, _, _ string) map[string]string {
	if arg == "" {
		return nil
	}
	b, err := os.ReadFile(arg)
	if err != nil {
		return nil
	}
	var doc struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return nil
	}
	return doc.Env
}
func (d *fakeCacheWarmDeps) ManagedSettingsProxyLayer(proto.ManagedLauncher, string, string) map[string]string {
	return nil
}
func (d *fakeCacheWarmDeps) ClaudeManagedEnvLayers() []string { return nil }
func (d *fakeCacheWarmDeps) ClaudeEnvLayers(probe ProbeView, ownSettings, profileDir, cwd, home string) ([]map[string]string, map[string]string) {
	read := func(arg, _, _ string) (map[string]string, error) {
		m := d.ReadSettingsEnvMap(arg, cwd, home)
		if m == nil {
			return nil, os.ErrNotExist
		}
		return m, nil
	}
	return ClaudeEnvLayers(NewProbeEnv(nil, probe.Env(), probe.Shell(), probe.Unset()), ownSettings, profileDir, cwd, home, read, func() []string { return nil })
}
func (d *fakeCacheWarmDeps) ProxyEnvKeys() []string { return ProxyEnvKeys() }
func (d *fakeCacheWarmDeps) Store() WarmStore       { return &d.store }
func (d *fakeCacheWarmDeps) Stamp(string) string    { return d.stamp }
func (d *fakeCacheWarmDeps) ManagedCatalog(name string) (proto.ManagedLauncher, bool) {
	l, ok := d.managed[name]
	return l, ok
}
func (d *fakeCacheWarmDeps) AssistantAgent(_ context.Context, launcher string) (string, error) {
	if a, ok := d.agents[launcher]; ok {
		return a, nil
	}
	return "claude", nil
}
func (d *fakeCacheWarmDeps) AssistantRuntime(launcher string) WarmRuntime {
	return d.runtimes[launcher]
}
func (d *fakeCacheWarmDeps) AgyChannelForRuntime(context.Context, WarmRuntime, string) (AgyChannel, error) {
	return d.agyChannel, nil
}
func (d *fakeCacheWarmDeps) ChannelEnvHash(map[string]string) string { return "rev" }
func (d *fakeCacheWarmDeps) AddNoProxy(ours string, lookup func(string) string) (string, string) {
	return modelswitch.AddNoProxy(ours, lookup)
}
func (d *fakeCacheWarmDeps) Lock()                          { d.mu.Lock() }
func (d *fakeCacheWarmDeps) Unlock()                        { d.mu.Unlock() }
func (d *fakeCacheWarmDeps) ProcessSession(string) Proc     { return d.proc }
func (d *fakeCacheWarmDeps) HasRunningSubagent(string) bool { return d.subagent }
func (d *fakeCacheWarmDeps) RememberExitError(_, err, _ string, _ Proc) {
	d.rememberedErr = err
}
func (d *fakeCacheWarmDeps) StopAndWaitOne(Proc) int {
	d.stopped++
	return 0
}
func (d *fakeCacheWarmDeps) AssistantModelDecision(context.Context, string) (string, modelswitch.Execution, bool) {
	return "", modelswitch.Execution{}, false
}
func (d *fakeCacheWarmDeps) IsVisitorSession(string) bool { return false }
func (d *fakeCacheWarmDeps) IsRouterSession(string) bool  { return false }
func (d *fakeCacheWarmDeps) ExecutionFingerprint(string, modelswitch.Execution) string {
	return d.stamp
}
func (d *fakeCacheWarmDeps) OriginToolPolicy(string) string      { return "" }
func (d *fakeCacheWarmDeps) LocalSessionProc(string) Proc        { return nil }
func (d *fakeCacheWarmDeps) RuntimeSessionID(string) bool        { return false }
func (d *fakeCacheWarmDeps) RuntimeStatus(string) (string, bool) { return "", false }
func (d *fakeCacheWarmDeps) RuntimeActiveCompaction(string) bool { return false }
func (d *fakeCacheWarmDeps) ForgetCacheWarm(string)              {}
func (d *fakeCacheWarmDeps) StartCacheWarmWith(string, string, string, string, string, Compaction, modelswitch.Execution, bool) (WarmProxy, string, string) {
	return nil, "", ""
}
func (d *fakeCacheWarmDeps) BindEntry(string, WarmProxy, string, string) {}
func (d *fakeCacheWarmDeps) Logf(format string, args ...any) {
	d.logs = append(d.logs, fmt.Sprintf(format, args...))
}

func TestCacheWarmResourcesExcludesUnsupportedAndSpare(t *testing.T) {
	on := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	c := NewCompaction("", "https://api.example.com/private-provider-path", true, "", nil)
	deps := &fakeCacheWarmDeps{
		home:  t.TempDir(),
		stamp: "s1",
		managed: map[string]proto.ManagedLauncher{
			"codex-provider": {Name: "codex-provider", Agent: "codex"},
			"other-provider": {Name: "other-provider", Agent: "agy"},
			"local-claude":   {Name: "local-claude", Agent: "claude", Local: true},
		},
	}

	for _, launcher := range []string{"codex-provider", "other-provider", "local-claude"} {
		if _, _, _, ok := CacheWarmResources(deps, "example", launcher, "", "", "", c, modelswitch.Execution{CacheKeepalive: on}, false); ok {
			t.Fatalf("launcher %s mounted a proxy", launcher)
		}
	}
	for _, e := range []modelswitch.Execution{{IsMain: true}, {FollowsSetting: true}, {CacheKeepalive: on, Strict: true}} {
		if _, _, _, ok := CacheWarmResources(deps, "example", "claude", "", "", "", c, e, false); ok {
			t.Fatalf("excluded execution %+v mounted proxy", e)
		}
	}
	if _, _, _, ok := CacheWarmResources(deps, "example", "claude", "", "", "", c, modelswitch.Execution{CacheKeepalive: on}, true); ok {
		t.Fatal("spare/guest mounted proxy")
	}
	if _, _, _, ok := CacheWarmResources(deps, "example", proto.ExternalLauncherPrefix+strings.Repeat("a", 32), "", "", "", c, modelswitch.Execution{CacheKeepalive: on}, false); ok {
		t.Fatal("external runtime mounted proxy")
	}
	if _, _, _, ok := CacheWarmResources(deps, "example", "claude", "", "", "", NewCompaction("", "https://api.example.com", false, "", nil), modelswitch.Execution{CacheKeepalive: on}, false); ok {
		t.Fatal("unknown endpoint mounted proxy")
	}

	// Active breaker bypasses proxy setup and logs without exposing the private upstream path.
	route := NewWarmRoute("gateway", "https://api.example.com/private-provider-path")
	deps.store.breaker.Trip(route, "s1")
	if _, _, _, ok := CacheWarmResources(deps, "example", "gateway", "", "", "", c, modelswitch.Execution{CacheKeepalive: on}, false); ok {
		t.Fatal("active cooldown did not bypass proxy setup")
	}
	joinedLogs := strings.Join(deps.logs, "\n")
	if !strings.Contains(joinedLogs, "launcher=gateway circuit=bypassed") || strings.Contains(joinedLogs, "private-provider-path") || strings.Contains(joinedLogs, "api.example.com") {
		t.Fatalf("unexpected bypass log %q", joinedLogs)
	}
}

func TestAgyCacheWarmResourcesPolicy(t *testing.T) {
	for _, k := range []string{"GEMINI_API_KEY", "PERSONA_AGY_MODEL_PROVIDER", "CLOUD_CODE_URL"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	policy := &assistantwire.CacheKeepalive{
		Enabled:         true,
		IntervalMinutes: 55,
		MaxRequests:     24,
		CloudCode:       assistantwire.CloudCodeKeepalive{Enabled: true},
	}
	c := NewCompaction("", "", true, "", nil)
	e := modelswitch.Execution{CacheKeepalive: policy}

	deps := &fakeCacheWarmDeps{home: t.TempDir(), stamp: "agy-s1"}
	rt := fakeWarmRuntime{agent: "agy", localCompaction: true, assistantEnv: true}

	if _, _, _, ok := AgyCacheWarmResources(deps, fakeWarmRuntime{agent: "agy", localCompaction: false, assistantEnv: true}, "agy", c, e, false); ok {
		t.Fatal("remote runtime without local compaction received proxy")
	}
	if _, _, _, ok := AgyCacheWarmResources(deps, fakeWarmRuntime{agent: "agy", localCompaction: true, assistantEnv: false}, "agy", c, e, false); ok {
		t.Fatal("runtime without assistant_environment received proxy")
	}
	legacy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	if _, _, _, ok := AgyCacheWarmResources(deps, rt, "agy", c, modelswitch.Execution{CacheKeepalive: legacy}, false); ok {
		t.Fatal("legacy Claude policy enabled agy")
	}
	deps.agyChannel = &fakeAgyChannel{authMode: "apikey"}
	if _, _, _, ok := AgyCacheWarmResources(deps, rt, "agy", c, e, false); ok {
		t.Fatal("non-oauth agy channel received proxy")
	}
	deps.agyChannel = &fakeAgyChannel{authMode: "oauth", env: map[string]string{"GEMINI_API_KEY": "example-key"}}
	if _, _, _, ok := AgyCacheWarmResources(deps, rt, "agy", c, e, false); ok {
		t.Fatal("API-key runtime received OAuth proxy")
	}
	deps.agyChannel = &fakeAgyChannel{authMode: "oauth", env: map[string]string{"PERSONA_AGY_MODEL_PROVIDER": "gemini"}}
	if _, _, _, ok := AgyCacheWarmResources(deps, rt, "agy", c, e, false); ok {
		t.Fatal("gemini provider override received Cloud Code proxy")
	}
	deps.agyChannel = &fakeAgyChannel{authMode: "oauth", env: map[string]string{"CLOUD_CODE_URL": "https://custom.cloudcode.example"}}
	res, route, stamp, ok := AgyCacheWarmResources(deps, rt, "agy", c, e, false)
	if !ok || res.CacheUpstream != "https://custom.cloudcode.example" || route.Upstream() != "https://custom.cloudcode.example" || stamp != "agy-s1" {
		t.Fatalf("unexpected custom agy resources: ok=%v res=%+v route=%+v stamp=%q", ok, res, route, stamp)
	}
	deps.store.breaker.Trip(route, stamp)
	if _, _, _, ok := AgyCacheWarmResources(deps, rt, "agy", c, e, false); ok {
		t.Fatal("bypassed agy route still mounted proxy")
	}
}

type fakeRecycleProc struct {
	Proc
	mu      sync.Mutex
	id      string
	agent   string
	alive   bool
	working bool
	busy    bool
	turnErr string
	kind    string
}

func (p *fakeRecycleProc) W122ID() string            { return p.id }
func (p *fakeRecycleProc) W122Agent() string         { return p.agent }
func (p *fakeRecycleProc) W122Alive() bool           { return p.alive }
func (p *fakeRecycleProc) W122Lock()                 { p.mu.Lock() }
func (p *fakeRecycleProc) W122Unlock()               { p.mu.Unlock() }
func (p *fakeRecycleProc) W122WorkingLocked() bool   { return p.working }
func (p *fakeRecycleProc) W122Busy() bool            { return p.busy }
func (p *fakeRecycleProc) W122TurnError() string     { return p.turnErr }
func (p *fakeRecycleProc) W122TurnErrorKind() string { return p.kind }

func TestRecycleTrippedCacheWarm(t *testing.T) {
	p := &fakeRecycleProc{id: "s1", agent: "claude", alive: true, turnErr: "502 upstream request failed"}
	deps := &fakeCacheWarmDeps{proc: p}

	// Alive working process refuses recycle.
	p.working = true
	if RecycleTrippedCacheWarm(deps, p) || deps.stopped != 0 {
		t.Fatal("working process was recycled")
	}
	// Alive idle process with active Claude subagent refuses recycle.
	p.working = false
	deps.subagent = true
	if RecycleTrippedCacheWarm(deps, p) || deps.stopped != 0 {
		t.Fatal("process with active subagent was recycled")
	}
	// Idle process remembers exit error before stopping.
	deps.subagent = false
	if !RecycleTrippedCacheWarm(deps, p) || deps.stopped != 1 || deps.rememberedErr != p.turnErr {
		t.Fatalf("recycle stopped=%d remembered=%q, want 1 and %q", deps.stopped, deps.rememberedErr, p.turnErr)
	}
	// Already replaced process succeeds without stopping again.
	deps.proc = &fakeRecycleProc{id: "s1"}
	if !RecycleTrippedCacheWarm(deps, p) || deps.stopped != 1 {
		t.Fatalf("replaced process should not be stopped again: stopped=%d", deps.stopped)
	}
}
