package codexhome

import "slices"

// RestoreDiscovered applies the hub's record of which inventory homes discovery added (proto.CodexConfig.AutoHomes),
// so a reconnected node can still retire them. It returns whether one inventory entry, as written (raw) and resolved
// (home), is only discovery's own report coming back. Any other entry is configuration: a home without a marker (from a
// hub or node that does not know the field, or stored before it existed) and one also written in the configuration
// under another spelling are protected. handed: the hub already handed this connection its inventory.
func RestoreDiscovered(configured, discovered map[string]bool, handed bool, auto []string, canonical func(string) string) func(raw, home string) bool {
	marked := map[string]bool{}
	for _, raw := range auto {
		if home := canonical(raw); home != "" && !configured[home] {
			marked[home], discovered[home] = true, true
		}
	}
	return func(raw, home string) bool {
		if !discovered[home] {
			return false
		}
		if marked[home] {
			return slices.Contains(auto, raw)
		}
		return handed
	}
}

// DiscoveredIn lists the inventory homes that only discovery added, for the hub to hand back.
func DiscoveredIn(homes []string, discovered map[string]bool) []string {
	var auto []string
	for _, home := range homes {
		if discovered[home] {
			auto = append(auto, home)
		}
	}
	return auto
}
