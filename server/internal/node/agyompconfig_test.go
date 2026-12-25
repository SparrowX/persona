//go:build !node_shard || node_agy

package node

import "testing"

// Pure AGY settings projection/validation and OMP YAML read/write tests live in
// server/internal/node/agentexec/agy/settings_test.go. Keep the live runtime
// catalog integration check here.
func TestAgyModelSettingsUseNativeCatalog(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := paseoEngineHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["launchers"] = []map[string]any{{"name": "agy", "agent": "agy", "models": []map[string]any{{"id": "future-model", "name": "Future Model"}}}}
	_ = dialRuntime(t, n, hello)
	if err := n.setAgySetting("model", "existing-model"); err != nil {
		t.Fatal(err)
	}
	settings, err := n.getAgySettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range settings {
		if setting.Key == "model" && (setting.Type != "enum" || len(setting.Options) != 2 || setting.Options[0] != "Future Model" || setting.Options[1] != "existing-model" || setting.Default != "") {
			t.Fatalf("native model options: %+v", setting)
		}
	}
}
