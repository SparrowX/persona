package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension/hostmodule"
)

// TestHealthX4HostOfferedDeviceToolsDispatchOverMCP proves the compliant wiring for the hub-owned health_* names:
// the manifest declares no mcp_tools (the hub reserves the family), so the composition supplies host offers; the
// manager resolves the exact claimed runtime, runs the shared space predicate and forwards mcp_tools.call to the real
// stdio plugin process, whose namespace is registered independently of the manifest contribution.
func TestHealthX4HostOfferedDeviceToolsDispatchOverMCP(t *testing.T) {
	h := newRecordConsumerHarness(t, "health", "../../../extensions/health")
	h.manager.extensions.runtimeAt("health").setProxy("health")
	if _, err := h.render("home", ""); err != nil {
		t.Fatalf("initialize Health plugin: %v", err)
	}
	provider, epoch := h.manager.extensions.reg.SnapshotExactWithSettingsEpoch("health")
	if provider == nil {
		t.Fatal("Health provider is not registered")
	}
	scope := db.ExtensionInstallationScope(provider.Record.StorageKey(), provider.Record.InstalledAt)
	binding := exttools.NewSpaceBinding("health", "health", "health", scope)

	names := map[string]string{
		"health_devices_query":   wire.MCPToolAccessRead,
		"health_tell_list":       wire.MCPToolAccessRead,
		"health_tell_receive":    wire.MCPToolAccessWrite,
		"health_workout_receipt": wire.MCPToolAccessRead,
		"health_workout_report":  wire.MCPToolAccessWrite,
	}
	h.manager.opts.HostTools = func(extensionID string) []HostToolDecl {
		if extensionID != "health" {
			return nil
		}
		out := make([]HostToolDecl, 0, len(names))
		for name, access := range names {
			out = append(out, HostToolDecl{ID: hostmodule.HostToolID(name), Access: access})
		}
		return out
	}
	h.manager.opts.HostSpaceBound = func(extensionID, toolID string) bool {
		return extensionID == "health" && names[toolID] != ""
	}
	h.manager.opts.HostSpaceAdmit = func(_ context.Context, extensionID, toolID string, _ exttools.SpaceCall, got exttools.SpaceBinding) bool {
		return extensionID == "health" && names[toolID] != "" && got.Installation() == scope && got.Space() == "health"
	}

	// The record-consumer harness runs the built Program from its own temp directory; the registry's package-presence
	// marker points at the absent managed install layout. Clear it so offer resolution sees the live runtime the
	// harness itself started (same bypass the harness uses for its direct process calls).
	if live := h.manager.extensions.reg.Get(provider.Record.ID); live != nil {
		live.Problem = ""
	}
	// The compatibility manifest declares the same five names for older managers.
	// On this manager each must resolve exactly once, as the host-managed offer,
	// and never as a manifest copy.
	offers := h.manager.offeredTools(t.Context())
	counts := map[string]int{}
	for _, tool := range offers {
		name := string(tool.item.ID)
		if names[name] == "" {
			continue
		}
		counts[name]++
		if !tool.hostManaged {
			t.Fatalf("%s must resolve as host-managed, got a manifest offer", name)
		}
	}
	for name := range names {
		if counts[name] != 1 {
			t.Fatalf("%s offered %d times, want exactly one: %+v", name, counts[name], offers)
		}
	}
	_, assistantOnly := h.manager.AgentTools(t.Context(), true)
	for name := range names {
		if mcpTestHasTool(assistantOnly, name) {
			t.Fatalf("%s emitted a duplicate manifest definition to assistant tools", name)
		}
	}

	ctx := connector.WithCallContext(t.Context(), connector.CallContext{ConversationID: "conv-host-tool"})
	ctx = connector.WithSpaceToolCallScope(ctx, true, "health", true, false, "conv-host-tool", binding)

	// Read tool: the generic extmgr read path forwards to the real plugin and returns its MCP result.
	res, handled := h.manager.CallTool(ctx, "server", "conv-host-tool", "health_devices_query", json.RawMessage(`{}`), true)
	if !handled {
		t.Fatal("CallTool did not resolve the host-managed health_devices_query offer")
	}
	if res.IsError {
		t.Fatalf("health_devices_query returned an error: %+v", res)
	}
	if text := mcpToolResultText(res); text == "" {
		t.Fatalf("empty tool result: %+v", res)
	}

	// The direct manifest read path must not serve the host-owned name either;
	// the ownership check runs before runtime readiness.
	slot := Installation{host: h.manager, provider: provider, epoch: epoch}
	if _, ok := slot.ReadTool(t.Context(), "health_devices_query"); ok {
		t.Fatal("ReadTool exposed host-managed health_devices_query from the manifest")
	}

	// Write tool resolves into the describe/approval pipeline rather than executing directly.
	if known, readOnly := h.manager.ToolAccess("health_tell_receive"); !known || readOnly {
		t.Fatalf("health_tell_receive access = (%v,%v), want known write", known, readOnly)
	}
	if _, ok := h.manager.offered(t.Context(), "health_workout_report", true); !ok {
		t.Fatal("write host tool missing from the resolved offers")
	}

	// Main chat carries the production main-space marker and must not reach a host-bound Health tool.
	mainCtx := connector.WithToolCallScope(t.Context(), true, false)
	mainRes, mainHandled := h.manager.CallTool(mainCtx, "server", "conv-main", "health_tell_list", json.RawMessage(`{}`), true)
	if !mainHandled {
		t.Fatal("the offer must still be resolved so the atomic gate can refuse it")
	}
	if !mainRes.IsError {
		t.Fatalf("main chat must not reach the health device tool: %+v", mainRes)
	}
}
