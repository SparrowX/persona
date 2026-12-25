package node

import (
	"cmp"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/cachewarm"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

type assistantCacheEntry struct {
	proxy     assistantCacheProxy
	launcher  string
	execution modelExecution
	stamp     string
	checking  bool
}
type assistantCachePool struct {
	mu      sync.Mutex
	entries map[string]*assistantCacheEntry
	breaker nodeassistant.CacheWarmBreaker
}

func (n *Node) cacheWarmPool() *assistantCachePool {
	if k := n.keeper(); k != nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.cacheWarm == nil {
			k.cacheWarm = &assistantCachePool{entries: map[string]*assistantCacheEntry{}}
		}
		return k.cacheWarm
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.assistantState.cacheWarm == nil {
		n.assistantState.cacheWarm = &assistantCachePool{entries: map[string]*assistantCacheEntry{}}
	}
	return n.assistantState.cacheWarm
}
func (b *assistantCachePool) put(id string, p assistantCacheProxy, launcher string, e modelExecution, stamp string) {
	b.mu.Lock()
	old := b.entries[id]
	if b.breaker.Disabled() {
		p.Forget()
	}
	b.entries[id] = &assistantCacheEntry{proxy: p, launcher: launcher, execution: e, stamp: stamp}
	b.mu.Unlock()
	if old != nil {
		old.proxy.Close()
	}
}
func (b *assistantCachePool) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, e := range b.entries {
		e.proxy.Close()
		delete(b.entries, id)
	}
	b.breaker.Clear()
}

func (b *assistantCachePool) setCacheWarmEnabled(enabled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.breaker.SetEnabled(enabled) {
		for _, entry := range b.entries {
			entry.proxy.Forget()
		}
	}
}

func (n *Node) cacheWarmLauncherStamp(launcher string) string {
	shell, _ := shellStamp(n.home, launcher)
	return n.executionFingerprint(launcher, modelExecution{}) + shell
}

func (n *Node) forgetCacheWarm(id string) {
	if id == "" {
		return
	}
	b := n.cacheWarmPool()
	b.mu.Lock()
	e := b.entries[id]
	b.mu.Unlock()
	if e != nil {
		e.proxy.Forget()
	}
}
func (n *Node) inputCacheWarm(id string) {
	if id == "" {
		return
	}
	b := n.cacheWarmPool()
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && !b.breaker.Disabled() {
		e.proxy.Input()
	}
}

func (p *assistantProc) cacheWarmTripped() bool {
	return p != nil && p.cacheProxy != nil && p.cacheProxy.Tripped()
}

// recycleTrippedCacheWarm runs under assistantLife. The result reader starts it separately so an in-flight send
// can finish waiting for controls or compaction without waiting on the reader.
func (n *Node) recycleTrippedCacheWarm(p *assistantProc) bool {
	return nodeassistant.RecycleTrippedCacheWarm(w122Deps{n: n}, p)
}

func (n *Node) recycleSendCacheWarm(ctx context.Context, p, recoveryProc *assistantProc, recoveryRevision uint64) error {
	if p == recoveryProc {
		if !n.detachAssistantForRestart(p, &recoveryRevision, true) {
			return errAssistantRecoveryTasks
		}
		if stopAndWait([]*assistantProc{p}) == 0 {
			return nil
		}
	} else if n.recycleTrippedCacheWarm(p) {
		return nil
	}
	return cacheWarmBusy(ctx)
}

func cacheWarmBusy(ctx context.Context) error {
	return refusal("busy", i18n.T(i18n.From(ctx), "assistant-conversation_segments.busy"), nil)
}

func (n *Node) startCacheWarm(id, launcher string, c assistantCompaction, e modelExecution, excluded bool) *cachewarm.Proxy {
	p, _, _ := n.startCacheWarmWith(id, launcher, "", "", "", c, e, excluded)
	return p
}

func (n *Node) startCacheWarmWith(id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*cachewarm.Proxy, string, string) {
	resources, route, stamp, ok := nodeassistant.CacheWarmResources(w122Deps{n: n, exec: e}, id, launcher, cwd, settings, configPath, w122CompactionView(c), e.Execution, excluded)
	if !ok {
		return nil, "", ""
	}
	b := n.cacheWarmPool()
	var adapter cachewarm.ProviderAdapter = cachewarm.AnthropicAdapter{}
	if h := n.assistantRuntime(launcher); h != nil && h.agent() == agyAgent {
		adapter = cachewarm.CloudCodeAdapter{}
	}
	p, err := cachewarm.NewWithProxy(id, resources.CacheUpstream, nodeassistant.CacheWarmProxyFunc(resources.ProxyEnv), n.logf, adapter)
	if err != nil {
		return nil, "", ""
	}
	p.SetTripHandler(func() {
		if b.breaker.Trip(route, stamp) {
			n.logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, nodeassistant.CacheWarmCooldown)
		}
	})
	upper, lower := addNoProxy(nodeassistant.CacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return p, upper, lower
}

// cacheWarmResources gives local and hosted starts identical scope, breaker checks, and precedence.
func (n *Node) cacheWarmResources(id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (runnerproto.Resources, nodeassistant.WarmRoute, string, bool) {
	return nodeassistant.CacheWarmResources(w122Deps{n: n, exec: e}, id, launcher, cwd, settings, configPath, w122CompactionView(c), e.Execution, excluded)
}

// claudeEffectiveProxyEnv resolves the effective proxy environment (both spellings of
// HTTP_PROXY, HTTPS_PROXY, ALL_PROXY and NO_PROXY) for a Claude assistant start,
// mirroring Claude Code's precedence (administrator policy > Persona settings >
// launcher/project/user settings > effective process environment) and managed-launcher
// dead-proxy stripping.
func (n *Node) claudeEffectiveProxyEnv(launcher, cwd, settings, configPath string, c assistantCompaction) map[string]string {
	return nodeassistant.ClaudeEffectiveProxyEnv(w122Deps{n: n}, launcher, cwd, settings, configPath, w122CompactionView(c))
}

func (n *Node) managedSettingsProxyLayer(l proto.ManagedLauncher, profileDir, endpoint string) map[string]string {
	env := managedSettingsEnv(l)
	if ours := env["NO_PROXY"]; mergesNoProxy(l) && ours != "" {
		user := n.userNoProxy(l, profileDir)
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if theirs := user[k]; theirs != "" {
				env[k] = mergeNoProxy(ours, theirs)
			} else {
				delete(env, k)
			}
		}
	}
	anyEnv := make(map[string]any, len(env))
	for k, v := range env {
		anyEnv[k] = v
	}
	for _, k := range n.deadSettingsProxies(anyEnv, cmp.Or(endpoint, l.BaseURL), profileDir) {
		env[k] = ""
	}
	return env
}

func readSettingsEnvMap(arg, cwd, home string) map[string]string {
	if arg == "" {
		return nil
	}
	s, err := readLauncherSettings(arg, cwd, home)
	if err != nil {
		return nil
	}
	env, _ := s["env"].(map[string]any)
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if str, ok := settingsEnvString(v); ok {
			out[k] = str
		}
	}
	return out
}

func envListToMap(list []string) map[string]string {
	return nodeassistant.EnvListToMap(list)
}

// applyCacheProxyNoProxy keeps loopback addresses out of HTTP_PROXY/ALL_PROXY
// when `personad launch` starts a managed Claude assistant whose generated
// settings point ANTHROPIC_BASE_URL at the local cache-warm proxy. It also
// preserves shell-only NO_PROXY entries for launchers that follow the shell's
// proxy instead of pinning their own bypass list.
func applyCacheProxyNoProxy(argv, env, clear []string, noProxyMerge map[string]string, nodeDir string, lookup func(string) string) ([]string, []string, error) {
	return nodeassistant.ApplyCacheProxyNoProxy(w122CacheSettingsPort{}, argv, env, clear, noProxyMerge, nodeDir, lookup)
}

// Refresh checks are bounded, once per entry at a time. The reaper itself never
// waits on a model service. A missing role/policy or changed execution discards it.
func (n *Node) sweepCacheWarm(ctx context.Context, now time.Time) {
	nodeassistant.SweepCacheWarm(w122Deps{n: n}, ctx, now)
}

// ---- W12-2 adapters merged from assistant_w12_2_keepalive_forward.go ----

// w122CacheSettingsPort adapts the package-level launcher-settings helpers
// used by applyCacheProxyNoProxy.
type w122CacheSettingsPort struct{}

func (w122CacheSettingsPort) SettingsArgIndex(argv []string) (string, int) {
	return settingsArgIndex(argv)
}

func (w122CacheSettingsPort) ReadSettings(arg string) (nodeassistant.CacheSettingsDoc, error) {
	settings, err := readLauncherSettings(arg, "", "")
	if err != nil {
		return nil, err
	}
	// Round-trip through JSON so the subpackage edits a typed RawMessage
	// document without naming the root any-map type. The original mutation
	// path also marshals the same decoded map, so values are equivalent.
	b, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return nodeassistant.ParseCacheSettings(b)
}

func (w122CacheSettingsPort) WriteModelSettings(dir, kind string, out []byte) (string, error) {
	return writeModelSettings(dir, kind, out)
}

func (w122CacheSettingsPort) AddNoProxy(ours string, lookup func(string) string) (string, string) {
	return addNoProxy(ours, lookup)
}

func (w122CacheSettingsPort) MergeNoProxy(a, b string) string {
	return mergeNoProxy(a, b)
}

// Wave 12-2 root adapters for the cache-warm keepalive cluster moved into
// internal/node/assistant. w122Deps implements the subpackage ports over the
// root Node; the concrete assistantProc accessors live in
// assistant_w12_2_reap_forward.go.

type w122Deps struct {
	n *Node
	// exec is the full root execution for calls that must write it back to a
	// root pool entry or a start (the embedded modelswitch.Execution alone
	// would drop node-only fields).
	exec modelExecution
}

// ---- proxy environment ----

func (d w122Deps) Home() string { return d.n.home }

func (d w122Deps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	return d.n.managedLauncher(name)
}

func (d w122Deps) ProviderEnv(l proto.ManagedLauncher, a, b string, c bool) map[string]string {
	return providerEnv(l, a, b, c)
}

func (d w122Deps) DefaultClaudeDir() string { return d.n.defaultClaudeDir() }

func (d w122Deps) KeptProbe(ctx context.Context, launcher string) (nodeassistant.ProbeView, error) {
	p, err := d.n.keptProbe(ctx, launcher)
	if err != nil {
		return nodeassistant.ProbeView{}, err
	}
	return nodeassistant.NewProbeView(p.Env, p.Shell, p.Unset), nil
}

func (d w122Deps) ManagedEnv(l proto.ManagedLauncher) []string { return managedEnv(l) }

func (d w122Deps) EnvClearFor(l proto.ManagedLauncher) []string { return envClearFor(l) }

func (d w122Deps) MergesNoProxy(l proto.ManagedLauncher) bool { return mergesNoProxy(l) }

func (d w122Deps) UserNoProxy(l proto.ManagedLauncher, profileDir string) map[string]string {
	return d.n.userNoProxy(l, profileDir)
}

func (d w122Deps) WithInheritedNoProxy(own []string, lookup func(string) string) []string {
	return withInheritedNoProxy(own, lookup)
}

func (d w122Deps) EnvList(m map[string]string) []string { return envList(m) }

func (d w122Deps) WithoutEnv(list, clear []string) []string { return withoutEnv(list, clear) }

func (d w122Deps) ReadSettingsEnvMap(arg, cwd, home string) map[string]string {
	return readSettingsEnvMap(arg, cwd, home)
}

func (d w122Deps) ManagedSettingsProxyLayer(l proto.ManagedLauncher, profileDir, endpoint string) map[string]string {
	return d.n.managedSettingsProxyLayer(l, profileDir, endpoint)
}

func (d w122Deps) ClaudeManagedEnvLayers() []string { return claudeManagedEnvLayers() }

func (d w122Deps) ClaudeEnvLayers(probe nodeassistant.ProbeView, ownSettings, profileDir, cwd, home string) ([]map[string]string, map[string]string) {
	p := Probe{Env: probe.Env(), Shell: probe.Shell(), Unset: probe.Unset()}
	return claudeEnvLayers(p, ownSettings, profileDir, cwd, home)
}

func (d w122Deps) ProxyEnvKeys() []string { return nodeassistant.ProxyEnvKeys() }

// ---- cache-warm pool ----

type w122WarmEntry struct{ e *assistantCacheEntry }

func (x w122WarmEntry) Launcher() string                 { return x.e.launcher }
func (x w122WarmEntry) Stamp() string                    { return x.e.stamp }
func (x w122WarmEntry) Execution() modelswitch.Execution { return x.e.execution.Execution }
func (x w122WarmEntry) Proxy() nodeassistant.WarmProxy   { return x.e.proxy }
func (x w122WarmEntry) Checking() bool                   { return x.e.checking }
func (x w122WarmEntry) SetChecking(v bool)               { x.e.checking = v }

type w122WarmStore struct{ b *assistantCachePool }

func (s w122WarmStore) Lock()   { s.b.mu.Lock() }
func (s w122WarmStore) Unlock() { s.b.mu.Unlock() }
func (s w122WarmStore) Now() time.Time {
	return s.b.breaker.Now()
}
func (s w122WarmStore) PruneBreakers(now time.Time) { s.b.breaker.Prune(now) }

func (s w122WarmStore) Entries() map[string]nodeassistant.WarmEntry {
	out := make(map[string]nodeassistant.WarmEntry, len(s.b.entries))
	for id, e := range s.b.entries {
		out[id] = w122WarmEntry{e: e}
	}
	return out
}

func (s w122WarmStore) Entry(id string) nodeassistant.WarmEntry {
	s.b.mu.Lock()
	e := s.b.entries[id]
	s.b.mu.Unlock()
	if e == nil {
		return nil
	}
	return w122WarmEntry{e: e}
}

func (s w122WarmStore) FinishCheck(id string, e nodeassistant.WarmEntry) {
	we, ok := e.(w122WarmEntry)
	if !ok {
		return
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	we.e.checking = false
	if s.b.entries[id] == we.e && we.e.proxy.Discarded() {
		delete(s.b.entries, id)
		we.e.proxy.Close()
	}
}

func (s w122WarmStore) SetEnabled(enabled bool) { s.b.setCacheWarmEnabled(enabled) }

func (s w122WarmStore) Bypassed(route nodeassistant.WarmRoute, stamp string) bool {
	return s.b.breaker.Bypassed(route, stamp)
}

func (s w122WarmStore) RetireEntry(id string, e nodeassistant.WarmEntry) {
	we, ok := e.(w122WarmEntry)
	s.b.mu.Lock()
	if ok && s.b.entries[id] == we.e {
		delete(s.b.entries, id)
	}
	s.b.mu.Unlock()
	if ok {
		we.e.proxy.Close()
	}
}

func (d w122Deps) Store() nodeassistant.WarmStore { return w122WarmStore{b: d.n.cacheWarmPool()} }

// ---- runtimes / agy channels ----

type w122WarmRuntime struct{ h *runtimeConn }

func (r w122WarmRuntime) Agent() string              { return r.h.agent() }
func (r w122WarmRuntime) LocalCompaction() bool      { return localAgyCompactionRuntime(r.h) }
func (r w122WarmRuntime) AssistantEnvironment() bool { return r.h.assistantEnvironment() }

func (d w122Deps) AssistantRuntime(launcher string) nodeassistant.WarmRuntime {
	h := d.n.assistantRuntime(launcher)
	if h == nil {
		return nil
	}
	return w122WarmRuntime{h: h}
}

type w122AgyChannel struct{ ch *agyChannelSpec }

func (c w122AgyChannel) AuthMode() string             { return c.ch.AuthMode }
func (c w122AgyChannel) Env() map[string]string       { return c.ch.Env }
func (c w122AgyChannel) SetEnv(env map[string]string) { c.ch.Env = env }
func (c w122AgyChannel) SetRev(rev string)            { c.ch.Rev = rev }

func (d w122Deps) AgyChannelForRuntime(ctx context.Context, rt nodeassistant.WarmRuntime, launcher string) (nodeassistant.AgyChannel, error) {
	h := rt.(w122WarmRuntime).h
	ch, err := d.n.agyChannelForRuntime(ctx, h, launcher)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, nil
	}
	return w122AgyChannel{ch: ch}, nil
}

func (d w122Deps) ChannelEnvHash(env map[string]string) string { return agyChannelEnvHash(env) }

func (d w122Deps) AddNoProxy(ours string, lookup func(string) string) (string, string) {
	return addNoProxy(ours, lookup)
}

// ---- node cache-warm operations ----

func (d w122Deps) Stamp(launcher string) string { return d.n.cacheWarmLauncherStamp(launcher) }

func (d w122Deps) ManagedCatalog(launcher string) (proto.ManagedLauncher, bool) {
	return d.n.managedCatalog(launcher)
}

func (d w122Deps) AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return d.n.assistantAgent(ctx, launcher)
}

func (d w122Deps) Lock()   { d.n.mu.Lock() }
func (d w122Deps) Unlock() { d.n.mu.Unlock() }

func (d w122Deps) ProcessSession(id string) nodeassistant.Proc {
	p := d.n.processes.Session(id)
	if p == nil {
		return nil
	}
	return p
}

func (d w122Deps) HasRunningSubagent(id string) bool { return d.n.hasRunningSubagent(id) }

func (d w122Deps) RememberExitError(id, turnErr, turnKind string, p nodeassistant.Proc) {
	d.n.rememberAssistantExitError(id, turnErr, turnKind, p.(*assistantProc))
}

func (d w122Deps) StopAndWaitOne(p nodeassistant.Proc) int {
	return stopAndWait([]*assistantProc{p.(*assistantProc)})
}

func (d w122Deps) AssistantModelDecision(ctx context.Context, id string) (string, modelswitch.Execution, bool) {
	launcher, exec, known := d.n.assistantModelDecision(ctx, id)
	return launcher, exec.Execution, known
}

func (d w122Deps) IsVisitorSession(id string) bool { return d.n.isVisitorSession(id) }
func (d w122Deps) IsRouterSession(id string) bool  { return d.n.isRouterSession(id) }

func (d w122Deps) ExecutionFingerprint(launcher string, e modelswitch.Execution) string {
	return d.n.executionFingerprint(launcher, modelExecution{Execution: e})
}

func (d w122Deps) OriginToolPolicy(origin string) string {
	return assistantOriginToolPolicy(origin)
}

func (d w122Deps) LocalSessionProc(id string) nodeassistant.Proc {
	p := d.n.localSessionProc(id)
	if p == nil {
		return nil
	}
	return p
}

func (d w122Deps) RuntimeSessionID(id string) bool { return runtimeSessionID(id) }

func (d w122Deps) RuntimeStatus(id string) (string, bool) {
	h, _, ok := d.n.runtimes.belongs(id)
	if !ok || h == nil {
		return "", false
	}
	return d.n.runtimeStatus(h, id), true
}

func (d w122Deps) RuntimeActiveCompaction(id string) bool {
	return d.n.runtimes.activeCompaction(id) != nil
}

func (d w122Deps) ForgetCacheWarm(id string) { d.n.forgetCacheWarm(id) }

func (d w122Deps) StartCacheWarmWith(id, launcher, cwd, settings, configPath string, c nodeassistant.Compaction, e modelswitch.Execution, excluded bool) (nodeassistant.WarmProxy, string, string) {
	p, upper, lower := d.n.startCacheWarmWith(id, launcher, cwd, settings, configPath, w122Compaction(c), d.exec, excluded)
	if p == nil {
		return nil, upper, lower
	}
	return p, upper, lower
}

func (d w122Deps) BindEntry(session string, proxy nodeassistant.WarmProxy, launcher, stamp string) {
	d.n.cacheWarmPool().put(session, proxy.(assistantCacheProxy), launcher, d.exec, stamp)
}

func (d w122Deps) Logf(format string, args ...any) { d.n.logf(format, args...) }

// w122Compaction projects the DTO back onto the root compaction value. The
// probe pointer is reconstructed for the unmanaged branch.
func w122Compaction(c nodeassistant.Compaction) assistantCompaction {
	var probe *Probe
	if pv := c.Probe(); pv != nil {
		probe = &Probe{Env: pv.Env(), Shell: pv.Shell(), Unset: pv.Unset()}
	}
	return assistantCompaction{
		profile:       c.Profile(),
		endpoint:      c.Endpoint(),
		endpointKnown: c.EndpointKnown(),
		ownSettings:   c.OwnSettings(),
		probe:         probe,
	}
}

// w122CompactionView projects the root compaction onto the subpackage DTO.
func w122CompactionView(c assistantCompaction) nodeassistant.Compaction {
	var probe *nodeassistant.ProbeView
	if c.probe != nil {
		pv := nodeassistant.NewProbeView(c.probe.Env, c.probe.Shell, c.probe.Unset)
		probe = &pv
	}
	return nodeassistant.NewCompaction(c.profile, c.endpoint, c.endpointKnown, c.ownSettings, probe)
}
