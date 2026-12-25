package healthhost

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// TestDeviceToolNamesMatchOwnerData pins the host-owned tool set between the Go
// offer the assistant wires into extmgr HostTools and the Python hub-tools
// ownership data the extension CI checks against the hub's reserved families.
// The extension manifest deliberately does not declare the names: a
// declaration conflicts on hubs without the owner exemption and exposes
// per-tool switches the host offer does not own.
func TestDeviceToolNamesMatchOwnerData(t *testing.T) {
	want := slices.Clone(DeviceToolNames())
	slices.Sort(want)

	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	manifestTools := manifest.Items("mcp_tools")
	if len(manifestTools) != 0 {
		t.Fatalf("manifest mcp_tools = %v, want no host-managed declarations; they are served by HostTools", manifestTools)
	}

	ownerRaw, err := os.ReadFile("../../../scripts/extensions/hub-host-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var owners struct {
		Owners map[string][]string `json:"owners"`
	}
	if err := json.Unmarshal(ownerRaw, &owners); err != nil {
		t.Fatal(err)
	}
	ownerTools, ok := owners.Owners[ProviderID]
	if !ok {
		t.Fatalf("hub-host-tools.json has no owner for %q", ProviderID)
	}
	slices.Sort(ownerTools)
	if !slices.Equal(ownerTools, want) {
		t.Fatalf("hub-host-tools.json owners[%q] = %v, want the host offer %v", ProviderID, ownerTools, want)
	}
}
