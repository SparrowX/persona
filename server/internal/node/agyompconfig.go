package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Antigravity CLI (agy) settings in ~/.gemini/antigravity-cli/settings.json, and Oh My Pi (omp) settings in
// ~/.omp/agent/config.yml. Pure catalog projection, validation, and JSON/YAML edits live in node/agentexec/agy
// (settings.go); this file holds path resolution, runtime catalog wiring, and serialized file IO.

func (n *Node) agyDataRoot() string { return agyDataRootIn(n.home) }

// agyDataRootIn is the agy CLI data directory (its sign-in and conversations) for home: $ANTIGRAVITY_CLI_CONFIG_DIR,
// else ~/.gemini/antigravity-cli, as the companion resolves its own.
func agyDataRootIn(home string) string { return usagemeterlocal.AgyDataRoot(home) }

func (n *Node) agyDesktopDataRoot() string {
	if dir := os.Getenv("ANTIGRAVITY_APP_DATA_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(n.home, ".gemini", "antigravity")
}

func (n *Node) agyConfigPath() string {
	p := filepath.Join(n.agyDataRoot(), "settings.json")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

func agySettingViewsToClaude(views []agy.SettingView) []ClaudeSetting {
	out := make([]ClaudeSetting, len(views))
	for i, v := range views {
		out[i] = ClaudeSetting{
			Key:     v.Key(),
			Title:   v.Title(),
			Detail:  v.Detail(),
			Type:    v.Type(),
			Options: v.Options(),
			Default: v.Default(),
			Value:   v.Value(),
		}
	}
	return out
}

func (n *Node) getAgySettings() ([]ClaudeSetting, error) {
	path := n.agyConfigPath()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	catalog, hasCatalog := n.agyRuntimeModels()
	views, err := agy.BuildAgySettings(path, b, catalog.Models, hasCatalog)
	if err != nil {
		return nil, err
	}
	return agySettingViewsToClaude(views), nil
}

func (n *Node) setAgySetting(key string, value any) error {
	var models []proto.AgentModel
	if key == "orchestrator.planner" || key == "orchestrator.executor" {
		catalog, _ := n.agyRuntimeModels()
		models = catalog.Models
	}
	path := n.agyConfigPath()
	agentConfigMu.Lock()
	defer agentConfigMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := agy.EditAgySettingJSON(path, b, key, value, models)
	if err != nil {
		return err
	}
	return writeConfigFile(path, out, 0o644)
}

func (n *Node) ompConfigPath() string {
	p := filepath.Join(n.home, ".omp", "agent", "config.yml")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

func (n *Node) getOmpSettings() ([]ClaudeSetting, error) {
	b, err := os.ReadFile(n.ompConfigPath())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return agySettingViewsToClaude(agy.BuildOmpSettings(string(b))), nil
}

func (n *Node) setOmpSetting(key string, value any) error {
	path := n.ompConfigPath()
	agentConfigMu.Lock()
	defer agentConfigMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := agy.EditOmpSettingYAML(b, key, value)
	if err != nil {
		return err
	}
	return writeConfigFile(path, out, 0o600)
}

func yamlSimpleParse(text string) map[string]any {
	entries := agy.YAMLSimpleParse(text)
	out := make(map[string]any, len(entries))
	for _, e := range entries {
		out[e.Key()] = e.Value()
	}
	return out
}
