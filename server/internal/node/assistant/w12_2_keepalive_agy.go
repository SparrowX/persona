package assistant

import (
	"context"
	"maps"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// Wave 12-2 Antigravity (agy) cache-warm resources and worker environment.

// AgyCacheWarmResources resolves the Cloud Code upstream for an agy runtime.
func AgyCacheWarmResources(d CacheWarmDeps, h WarmRuntime, launcher string, c Compaction, e modelswitch.Execution, excluded bool) (runnerproto.Resources, WarmRoute, string, bool) {
	if !h.LocalCompaction() || !h.AssistantEnvironment() || excluded || e.Strict || e.CacheKeepalive == nil || !e.CacheKeepalive.Enabled || !e.CacheKeepalive.Valid() || !e.CacheKeepalive.CloudCode.Enabled || !c.EndpointKnown() {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	d.Store().SetEnabled(true)
	ch, err := d.AgyChannelForRuntime(context.Background(), h, launcher)
	if err != nil || ch != nil && ch.AuthMode() != "oauth" {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	env := EnvListToMap(os.Environ())
	if ch != nil {
		maps.Copy(env, ch.Env())
	}
	if strings.TrimSpace(env["GEMINI_API_KEY"]) != "" || strings.EqualFold(env["PERSONA_AGY_MODEL_PROVIDER"], "gemini") || strings.EqualFold(env["PERSONA_AGY_MODEL_PROVIDER"], "openai") {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	upstream := strings.TrimSpace(env["CLOUD_CODE_URL"])
	if upstream == "" {
		upstream = "https://cloudcode-pa.googleapis.com"
	}
	route := NewWarmRoute(launcher, upstream)
	stamp := d.Stamp(launcher)
	if d.Store().Bypassed(route, stamp) {
		return runnerproto.Resources{}, route, stamp, false
	}
	return runnerproto.Resources{CachePolicy: e.CacheKeepalive, CacheUpstream: upstream, ProxyEnv: ResolveProxyEnvFromLayers(nil, env, d.ProxyEnvKeys())}, route, stamp, true
}

// AgyCacheWarmEnvironment builds the worker environment for an agy session. A
// lease starts before the runtime assigns its id and is bound only after a
// successful start.
func AgyCacheWarmEnvironment(d CacheWarmDeps, h WarmRuntime, id, launcher string, ch AgyChannel, env map[string]string, e modelswitch.Execution, excluded bool) (map[string]string, func(), func(string), bool) {
	noop := func() {}
	bindNoop := func(string) {}
	c := NewCompaction("", "", true, "", nil)
	resources, _, _, ok := AgyCacheWarmResources(d, h, launcher, c, e, excluded)
	if !ok {
		d.ForgetCacheWarm(id)
		entry := d.Store().Entry(id)
		if entry != nil && entry.Proxy().Tripped() {
			retire := func(string) {
				d.Store().RetireEntry(id, entry)
			}
			return env, noop, retire, true
		}
		return env, noop, bindNoop, false
	}
	b := d.Store()
	entry := b.Entry(id)
	var p WarmProxy
	fresh := false
	if entry != nil && !entry.Proxy().Tripped() && entry.Launcher() == launcher && entry.Stamp() == d.ExecutionFingerprint(launcher, modelswitch.Execution{}) && entry.Execution().Model == e.Model && entry.Execution().Effort == e.Effort && entry.Execution().Fingerprint == e.Fingerprint && entry.Execution().IsMain == e.IsMain && entry.Execution().Interactive == e.Interactive && entry.Execution().SupervisionInstructions == e.SupervisionInstructions && entry.Execution().Origin == e.Origin && entry.Execution().SessionProfile == e.SessionProfile && (!e.StyleResolved || entry.Execution().StyleInstructions == e.StyleInstructions) && (!e.SystemPromptResolved || entry.Execution().SystemPrompt == e.SystemPrompt) {
		p = entry.Proxy()
	} else {
		proxy, _, _ := d.StartCacheWarmWith(id, launcher, "", "", "", c, e, excluded)
		if proxy == nil {
			return env, noop, bindNoop, false
		}
		p = proxy
		fresh = true
	}
	result := maps.Clone(env)
	if result == nil {
		result = map[string]string{}
	}
	result["CLOUD_CODE_URL"] = p.BaseURL()
	upper, lower := d.AddNoProxy(CacheProxyLoopbackNoProxy, func(k string) string {
		if v := result[k]; v != "" {
			return v
		}
		return resources.ProxyEnv[k]
	})
	result["NO_PROXY"], result["no_proxy"] = upper, lower
	// Channel settings override per-worker settings in the companion. Keep both consistent.
	if ch != nil {
		ch.SetEnv(maps.Clone(ch.Env()))
		channelEnv := ch.Env()
		if channelEnv == nil {
			channelEnv = map[string]string{}
			ch.SetEnv(channelEnv)
		}
		channelEnv["CLOUD_CODE_URL"] = p.BaseURL()
		channelEnv["NO_PROXY"], channelEnv["no_proxy"] = upper, lower
		ch.SetRev(d.ChannelEnvHash(channelEnv))
	}
	if !fresh {
		return result, noop, bindNoop, false
	}
	bound := false
	release := func() {
		if !bound {
			p.Close()
		}
	}
	bind := func(session string) {
		if session != "" && !bound {
			bound = true
			d.BindEntry(session, p, launcher, d.ExecutionFingerprint(launcher, modelswitch.Execution{}))
		}
	}
	if id != "" {
		bind(id)
	}
	return result, release, bind, fresh && id != ""
}
