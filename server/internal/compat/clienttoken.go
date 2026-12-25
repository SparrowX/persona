package compat

import (
	"strconv"
	"strings"
)

// clientTokenCharset bounds the characters allowed in a client identity token
// so a header cannot inject log lines or break the wire contract.
const clientTokenCharset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._+-"

// clientChannelCharset bounds a release-channel token (for example "beta").
const clientChannelCharset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"

// ParseClientToken accepts a bounded "platform/version" client token. It returns
// the platform and version separately; an absent, malformed or overlong token
// yields empty strings.
func ParseClientToken(value string) (platform, version string) {
	value = strings.TrimSpace(value)
	platform, version, ok := strings.Cut(value, "/")
	if !ok || len(value) > 128 || platform == "" || version == "" {
		return "", ""
	}
	for _, part := range []string{platform, version} {
		if strings.Trim(part, clientTokenCharset) != "" {
			return "", ""
		}
	}
	return platform, version
}

// ParseClientInstance binds web REST requests to the same tab's hello. It is an
// opaque, bounded token, never a credential or a durable device ID.
func ParseClientInstance(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 128 || strings.Trim(value, clientTokenCharset) != "" {
		return ""
	}
	return value
}

// ParseClientBuild decodes a client app-build token as int64. Apple's 12-digit
// UTC build exceeds int32 but fits int64; an absent, malformed or negative
// value is the zero build the floor check treats as missing.
func ParseClientBuild(raw string) int64 {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

// ParseClientChannel validates a release-channel token for per-unit build
// floors. An empty or overlong/illegal token is the platform default channel
// rather than reaching the floor lookup unsanitized. The returned token is not
// lower-cased; floor lookup canonicalizes it.
func ParseClientChannel(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > 32 || strings.Trim(value, clientChannelCharset) != "" {
		return ""
	}
	return value
}
