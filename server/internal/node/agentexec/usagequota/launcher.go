// Pure launcher-gateway quota metadata decisions. The HTTP call, the apiKeyHelper subprocess and the
// RPC map projection stay in the node root; this is only the environment precedence that decides which
// gateway and key a launcher probe exposes.

package usagequota

// launcherGatewayEnv resolves the gateway base URL and the environment-provided key from a launcher
// probe environment. The Anthropic variables take precedence over the OpenAI ones, and the auth token
// is preferred over the API key.
func launcherGatewayEnv(env map[string]string) (base, key string) {
	base = firstNonEmpty(env["ANTHROPIC_BASE_URL"], env["OPENAI_BASE_URL"])
	key = firstNonEmpty(env["ANTHROPIC_AUTH_TOKEN"], env["ANTHROPIC_API_KEY"], env["OPENAI_API_KEY"])
	return base, key
}

// firstNonEmpty returns the first non-empty value, or "" when all are empty.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
