package agentexec

import "github.com/nwverse/persona/server/internal/proto"

// LauncherView is a launcher as launchers.list answers: the launcher wire value
// plus the agent it starts, for hubs that read agent_type.
type LauncherView struct {
	proto.Launcher
	AgentType string `json:"agent_type,omitempty"`
}

// TypedLaunchers dedupes launchers by name, fills the historical agent_type
// field, and projects each launcher's driver descriptor from registry. A nil
// registry preserves the static built-in projection.
func TypedLaunchers(list []proto.Launcher, registry *Registry) []LauncherView {
	out := make([]LauncherView, 0, len(list))
	seen := map[string]bool{}
	for _, l := range list {
		if seen[l.Name] {
			continue
		}
		agentType := l.Agent
		if agentType == "" {
			agentType = string(FamilyForName(l.Name))
		}
		l.Driver = registry.WireForLauncher(l)
		// Outside the legacy agy sign-in path, only a live descriptor+invoker
		// pair authorizes this bit. Recompute it rather than trusting any value
		// carried through an internal launcher projection. Disconnect/reconnect
		// revocation therefore takes effect on the next launchers.list read.
		if isRuntimeLauncherSource(l.Source) && l.Source != string(FamilyAgy) {
			_, _, _, dynamic := LookupDynamicModelInvoker(registry, l.Source, agentType)
			l.ModelRun = dynamic
		}
		out = append(out, LauncherView{Launcher: l, AgentType: agentType})
		seen[l.Name] = true
	}
	return out
}
