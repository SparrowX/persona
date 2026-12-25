package httpauth

import "net/http"

// Agent settings routes read and write each agent's own settings on a machine through its node.
// The hub relays the arbitrary settings object and the raw node response; the generic body decode,
// the session-id injection and the node timeout stay in the root's proxy adapter. This file owns
// the ten route literals and the agent method mapping; the root supplies narrow Get/Set handler
// ports and owns the locale injection (the claude methods add the request language).

// AgentSettingsDeps binds the ten /machines/{mid}/{agent}-settings routes to the hub root.
type AgentSettingsDeps = agentSettingsDeps

type agentSettingsDeps struct {
	// Get returns the GET node-relay handler for method. WithLocale makes the root build the
	// request-language params the claude GET sends.
	Get func(method string, withLocale bool) http.HandlerFunc
	// Set returns the PUT node-relay handler for method. WithLocale makes the root inject the
	// request language into the decoded body (the claude PUT sends it alongside the setting).
	Set func(method string, withLocale bool) http.HandlerFunc
}

// RegisterAgentSettingsRoutes mounts the five read/write agent-settings pairs on the protected app
// api mux, at the same point in registerAPIRoutes as the old h.agentSettingsRoutes registrar.
func RegisterAgentSettingsRoutes(mux *http.ServeMux, d AgentSettingsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/claude-settings", d.Get("claude.settings", true))
	mux.HandleFunc("PUT /api/v1/machines/{mid}/claude-settings", d.Set("claude.settings.set", true))
	mux.HandleFunc("GET /api/v1/machines/{mid}/codex-settings", d.Get("codex.settings", false))
	mux.HandleFunc("PUT /api/v1/machines/{mid}/codex-settings", d.Set("codex.settings.set", false))
	mux.HandleFunc("GET /api/v1/machines/{mid}/agy-settings", d.Get("agy.settings", false))
	mux.HandleFunc("PUT /api/v1/machines/{mid}/agy-settings", d.Set("agy.settings.set", false))
	mux.HandleFunc("GET /api/v1/machines/{mid}/omp-settings", d.Get("omp.settings", false))
	mux.HandleFunc("PUT /api/v1/machines/{mid}/omp-settings", d.Set("omp.settings.set", false))
	mux.HandleFunc("GET /api/v1/machines/{mid}/grok-settings", d.Get("grok.settings", false))
	mux.HandleFunc("PUT /api/v1/machines/{mid}/grok-settings", d.Set("grok.settings.set", false))
}
