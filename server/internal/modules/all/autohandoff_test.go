//go:build !persona_core_only

package all

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// publishedAutoHandoffExtensions are the standard built-ins whose same-ID
// packages are published on the official marketplace. Issue #41259 (Phase
// U3-1) opted the first 14 in, and Wave C6 (#36339) adds recording now that
// extensions/recording/ ships as a standalone official package.
var publishedAutoHandoffExtensions = []string{
	"briefing",
	"cache-monitor",
	"deepseek-speech",
	"github",
	"imessage",
	"knowledge-history",
	"mail",
	"openai-speech",
	"outbound-style",
	"proposal-brief",
	"recording",
	"second-opinion",
	"volc",
	"web-publishing",
	"weekly-review",
}

// githubCILogHost is the one network destination the approved GitHub A2
// package adds to the legacy built-in grant (see extmgr.githubCILogHost). It
// still requires the owner's one-time permission confirmation; the unattended
// path fails closed instead of granting it silently.
const githubCILogHost = "*.blob.core.windows.net"

func registeredStandardManifest(t *testing.T, id string) (builtinext.StandardExtension, *extension.Manifest, bool) {
	t.Helper()
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		manifest, err := extension.Parse(desc.Manifest)
		if err == nil && manifest.ID == id {
			return desc, manifest, true
		}
	}
	return builtinext.StandardExtension{}, nil, false
}

// TestPublishedExtensionsOptInToAutoHandoff pins the composition-root policy
// for every published standard extension. A build trimmed with
// persona_without_<id> omits the registration, so that case is skipped rather
// than failed; the default build exercises all 15.
func TestPublishedExtensionsOptInToAutoHandoff(t *testing.T) {
	for _, id := range publishedAutoHandoffExtensions {
		t.Run(id, func(t *testing.T) {
			desc, _, ok := registeredStandardManifest(t, id)
			if !ok {
				t.Skipf("%s is not registered in this build", id)
			}
			if !desc.AutoHandoff {
				t.Fatalf("%s must set AutoHandoff: true (published official package)", id)
			}
			if desc.DisableBuiltinHandoff {
				t.Fatalf("%s must keep the explicit owner-initiated handoff enabled", id)
			}
		})
	}
}

// TestPublishedExtensionsRealManifestHandoffParity compares the exact manifest
// the composition root registers (server/extensions/<id>/manifest.json) with
// the published market package (extensions/<id>/persona-extension.json) and
// checks the host-owned shape the handoff upgrade requires: preserved runtime
// RPC/HTTP, node program platforms, every contribution id, and no new granted
// capability. The extmgr package runs the authoritative builtinHandoffShape /
// market-upgrade predicates against these same files.
func TestPublishedExtensionsRealManifestHandoffParity(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	serverExtDir := filepath.Join(wd, "..", "..", "..", "extensions")
	marketExtDir := filepath.Join(wd, "..", "..", "..", "..", "extensions")

	for _, id := range publishedAutoHandoffExtensions {
		t.Run(id, func(t *testing.T) {
			desc, builtin, ok := registeredStandardManifest(t, id)
			if !ok {
				t.Skipf("%s is not registered in this build", id)
			}

			// The registered bytes are the embedded server manifest, not a
			// test-only copy.
			serverRaw, err := os.ReadFile(filepath.Join(serverExtDir, id, "manifest.json"))
			if err != nil {
				t.Fatalf("read server manifest: %v", err)
			}
			if !bytes.Equal(desc.Manifest, serverRaw) {
				t.Fatalf("registered manifest for %s differs from server/extensions/%s/manifest.json", id, id)
			}

			marketRaw, err := os.ReadFile(filepath.Join(marketExtDir, id, "persona-extension.json"))
			if err != nil {
				t.Fatalf("read published market manifest: %v", err)
			}
			market, err := extension.Parse(marketRaw)
			if err != nil {
				t.Fatalf("parse market manifest: %v", err)
			}
			if market.ID != id {
				t.Fatalf("market manifest id = %q, want %q", market.ID, id)
			}

			// Runtime: a host that serves HTTP or speaks RPC must not lose it.
			if builtin.Runtime != nil {
				if builtin.Runtime.HTTP && (market.Runtime == nil || !market.Runtime.HTTP) {
					t.Error("market package drops HTTP runtime the built-in has")
				}
				if builtin.Runtime.SpeaksRPC() && !market.Runtime.SpeaksRPC() {
					t.Error("market package drops the RPC runtime the built-in has")
				}
			}

			// Node program: same systems and every per-platform command.
			if node := builtin.NodeProgram(); node != nil {
				next := market.NodeProgram()
				if next == nil {
					t.Fatal("market package drops the node program the built-in has")
				}
				if !slices.Equal(node.Systems(), next.Systems()) {
					t.Errorf("node systems = %v, want %v", next.Systems(), node.Systems())
				}
				for platform := range node.Command.ByPlatform {
					if next.Command.ByPlatform[platform] == "" {
						t.Errorf("market node program lacks platform %s", platform)
					}
				}
				if node.HTTP && !next.HTTP {
					t.Error("market node program drops HTTP")
				}
				if node.SpeaksRPC() && !next.SpeaksRPC() {
					t.Error("market node program drops RPC")
				}
			}

			// Every contribution id the built-in exposes must remain offered.
			for point, required := range builtin.Contributions() {
				offered := market.Items(point)
				for _, item := range required {
					if !slices.Contains(offered, item) {
						t.Errorf("market package is missing %s contribution %q", point, item)
					}
				}
			}

			// Permissions: the market package may only ask for what the built-in
			// already granted, apart from the one approved GitHub A2 host, which
			// the owner confirms and the unattended path never grants silently.
			added := addedNetworkHosts(builtin.Permissions.Network, market.Permissions.Network)
			switch id {
			case "github":
				if !slices.Equal(added, []string{githubCILogHost}) {
					t.Fatalf("github added network hosts = %v, want only %s", added, githubCILogHost)
				}
				covered := market.Permissions
				covered.Network = slices.DeleteFunc(slices.Clone(covered.Network), func(host string) bool {
					return host == githubCILogHost
				})
				if !builtin.Permissions.Covers(covered) {
					t.Error("github package asks for something beyond the approved CI-log host")
				}
			default:
				if len(added) != 0 {
					t.Errorf("unexpected new network hosts %v", added)
				}
				if !builtin.Permissions.Covers(market.Permissions) {
					t.Error("market permissions are not covered by the built-in grant (would require consent)")
				}
			}
		})
	}
}

func addedNetworkHosts(before, after []string) []string {
	var added []string
	for _, host := range after {
		if !slices.Contains(before, host) {
			added = append(added, host)
		}
	}
	slices.Sort(added)
	return added
}
