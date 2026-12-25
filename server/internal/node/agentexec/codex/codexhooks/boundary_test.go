package codexhooks_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestBoundaryArgs(t *testing.T) {
	args := codexhooks.BoundaryArgs(`exec /opt/persona-node codex-boundary --persona-home /tmp/home key-1`)
	if len(args) != 2 || args[0] != "-c" {
		t.Fatalf("args = %#v", args)
	}
	if !strings.Contains(args[1], codexhooks.BoundaryMatcher) ||
		!strings.Contains(args[1], `onFailure="block"`) ||
		!strings.Contains(args[1], `codex-boundary`) {
		t.Fatalf("unexpected -c hook arg: %s", args[1])
	}
}

// TestVerifyAndAttestBoundaryHook covers the complete native trust attestation
// matrix migrated from server/internal/node/codex_write_boundary_hook_test.go.
func TestVerifyAndAttestBoundaryHook(t *testing.T) {
	const wantCmd = "exec /opt/persona-node codex-boundary --persona-home /tmp/home key-1"
	baseHook := map[string]any{
		"key":         "here",
		"eventName":   "preToolUse",
		"matcher":     codexhooks.BoundaryMatcher,
		"handlerType": "command",
		"command":     wantCmd,
		"currentHash": "sha256:sample",
		"enabled":     true,
		"timeoutSec":  nodeclient.CodexBoundaryTimeoutSeconds,
		"source":      "sessionFlags",
	}
	marshalList := func(hooks ...map[string]any) json.RawMessage {
		if len(hooks) == 0 {
			return json.RawMessage(`{}`)
		}
		b, err := json.Marshal(map[string]any{"data": []any{map[string]any{"hooks": hooks}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	observer := map[string]any{
		"command":     "observer",
		"enabled":     true,
		"eventName":   "preToolUse",
		"matcher":     "",
		"async":       true,
		"trustStatus": "trusted",
	}

	for _, tc := range []struct {
		name           string
		trust          string
		wantStartupErr bool
		wantThreadErr  bool
		wantAttestErr  bool
	}{
		{"missing", "", true, false, false},
		{"untrusted", "untrusted", false, false, true},
		{"untrusted digest", "changed", false, false, true},
		{"user config at startup", "user-start", true, false, false},
		{"user config in thread", "user-thread", false, true, false},
		{"conflicting input rewriter", "overlap", false, true, false},
		{"trusted", "trusted", false, false, false},
		{"managed", "managed", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Startup phase (forThread=false).
			var startupRaw json.RawMessage
			if tc.trust == "" {
				startupRaw = marshalList()
			} else {
				meta := maps.Clone(baseHook)
				meta["trustStatus"] = "untrusted"
				if tc.trust == "user-start" {
					meta["source"] = "user"
				}
				startupRaw = marshalList(meta, observer)
			}
			startupMatch, err := codexhooks.VerifyListedBoundaryHook(startupRaw, wantCmd, false)
			if (err != nil) != tc.wantStartupErr {
				t.Fatalf("startup verify err = %v, wantErr = %v", err, tc.wantStartupErr)
			}
			if err != nil {
				return
			}
			trustCfg := codexhooks.BoundaryTrustConfig(startupMatch)
			wantCfg := map[string]map[string]string{"here": {"trusted_hash": "sha256:sample"}}
			if !reflect.DeepEqual(trustCfg, wantCfg) {
				t.Fatalf("BoundaryTrustConfig = %#v, want %#v", trustCfg, wantCfg)
			}

			// Thread phase (forThread=true).
			meta := maps.Clone(baseHook)
			meta["trustStatus"] = tc.trust
			switch tc.trust {
			case "user-thread":
				meta["source"], meta["trustStatus"] = "user", "trusted"
			case "changed":
				meta["trustStatus"], meta["currentHash"] = "trusted", "sha256:changed"
			}
			addition := observer
			if tc.trust == "overlap" {
				meta["trustStatus"] = "trusted"
				addition = map[string]any{
					"command":     "other",
					"enabled":     true,
					"eventName":   "preToolUse",
					"matcher":     "^(Bash|Write)$",
					"trustStatus": "trusted",
				}
			}
			threadMatch, err := codexhooks.VerifyListedBoundaryHook(marshalList(meta, addition), wantCmd, true)
			if (err != nil) != tc.wantThreadErr {
				t.Fatalf("thread verify err = %v, wantErr = %v", err, tc.wantThreadErr)
			}
			if err != nil {
				return
			}
			err = codexhooks.AttestBoundaryHook(threadMatch, startupMatch.CurrentHash())
			if (err != nil) != tc.wantAttestErr {
				t.Fatalf("attest err = %v, wantErr = %v", err, tc.wantAttestErr)
			}
		})
	}
}
