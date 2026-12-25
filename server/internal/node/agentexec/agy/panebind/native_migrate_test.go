package panebind

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestParseNativeAuthMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"oauth", proto.AgyAuthModeOAuth, true},
		{" OAuth ", proto.AgyAuthModeOAuth, true},
		{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey, true},
		{"  GEMINI-API-KEY\t", proto.AgyAuthModeGeminiAPIKey, true},
		{"", "", false},
		{"   ", "", false},
		{"api-key", "", false},
		{"gemini", "", false},
		{"native", "", false},
		{"oauth2", "", false},
	} {
		got, ok := ParseNativeAuthMode(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseNativeAuthMode(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestNewNativeMigrateChannelSpec(t *testing.T) {
	for _, mode := range []string{"oauth", " OAUTH ", "gemini-api-key", " Gemini-API-Key "} {
		spec, ok := NewNativeMigrateChannelSpec(mode)
		if !ok || spec == nil {
			t.Fatalf("NewNativeMigrateChannelSpec(%q) failed", mode)
		}
		wantMode, _ := ParseNativeAuthMode(mode)
		if spec.ID != "native" || spec.AuthMode != wantMode || !spec.Migrate || spec.Rev != "" || spec.Scope != "" || len(spec.Env) != 0 {
			t.Fatalf("NewNativeMigrateChannelSpec(%q) = %+v", mode, spec)
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatalf("marshal %q: %v", mode, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal %q: %v", mode, err)
		}
		if obj["id"] != "native" || obj["auth_mode"] != wantMode || obj["migrate"] != true {
			t.Fatalf("wire JSON = %s", raw)
		}
		for _, forbidden := range []string{"rev", "scope", "env"} {
			if _, exists := obj[forbidden]; exists {
				t.Fatalf("wire JSON unexpectedly carried %q: %s", forbidden, raw)
			}
		}
	}
	for _, bad := range []string{"", "managed", "agy@work", "api_key"} {
		if spec, ok := NewNativeMigrateChannelSpec(bad); ok || spec != nil {
			t.Fatalf("NewNativeMigrateChannelSpec(%q) = (%+v, %v), want (nil, false)", bad, spec, ok)
		}
	}
}

func TestRapidNativeMigrateChannelSpecInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.OneOf(
			rapid.SampledFrom([]string{"oauth", "gemini-api-key", "OAUTH", "Gemini-API-Key", " oauth ", "\tgemini-api-key\n", "", "native", "api-key"}),
			rapid.String(),
		).Draw(t, "raw")
		trimmed := strings.ToLower(strings.TrimSpace(raw))
		expectValid := trimmed == proto.AgyAuthModeOAuth || trimmed == proto.AgyAuthModeGeminiAPIKey

		canonical, ok := ParseNativeAuthMode(raw)
		if ok != expectValid {
			t.Fatalf("ParseNativeAuthMode(%q) ok = %v, want %v", raw, ok, expectValid)
		}
		spec, specOK := NewNativeMigrateChannelSpec(raw)
		if specOK != expectValid {
			t.Fatalf("NewNativeMigrateChannelSpec(%q) ok = %v, want %v", raw, specOK, expectValid)
		}
		if !expectValid {
			if canonical != "" || spec != nil {
				t.Fatalf("invalid input %q produced (%q, %+v)", raw, canonical, spec)
			}
			return
		}
		if canonical != trimmed || spec.ID != "native" || spec.AuthMode != trimmed || !spec.Migrate || spec.Rev != "" || spec.Scope != "" || spec.Env != nil {
			t.Fatalf("unexpected spec for %q: canonical=%q spec=%+v", raw, canonical, spec)
		}
	})
}
