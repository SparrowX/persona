package models

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReadonlyLaunchersOn lists launchers on machineID permitted for read-only work,
// falling back to plain claude when the node listing fails and Claude is present.
func (c *Component) ReadonlyLaunchersOn(ctx context.Context, machineID, claudeVersion string) []string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := c.PickerLaunchers(cctx, machineID)
	if err != nil && claudeVersion != "" {
		return []string{"claude"}
	}
	var matched []assistantwire.ConfiguredLauncher
	seen := map[string]bool{}
	for _, l := range list {
		if l.Name == "" || seen[l.Name] {
			continue
		}
		if ReplacementReadonlyCompatible(l.Name, l.AgentType, l.Source) &&
			(l.AgentType == "claude" || l.AgentType == "codex" || (l.AgentType == "agy" && compat.Source(l.Source) == proto.HostAgy)) {
			seen[l.Name] = true
			matched = append(matched, l)
		}
	}
	SortReplacementOrder(matched, func(l assistantwire.ConfiguredLauncher) (string, string) {
		return l.Name, l.AgentType
	})
	names := make([]string, 0, len(matched))
	for _, l := range matched {
		names = append(names, l.Name)
	}
	return names
}
