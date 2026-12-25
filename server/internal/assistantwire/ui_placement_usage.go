package assistantwire

import "slices"

const CapabilityUIPlacementsUsageV1 = "ui_placements_usage_v1"

var placementUsageRoutes = []string{
	"GET " + UIPlacementsPath + "/usage",
	"POST " + UIPlacementsPath + "/usage",
	"PATCH " + UIPlacementsPath + "/usage",
	"DELETE " + UIPlacementsPath + "/usage",
	"GET " + PrivateUIPlacementsPath + "/usage",
	"POST " + PrivateUIPlacementsPath + "/usage",
	"PATCH " + PrivateUIPlacementsPath + "/usage",
	"DELETE " + PrivateUIPlacementsPath + "/usage",
}

// UIPlacementUsageRoutes are bound to the same owners as their placement resources.
func UIPlacementUsageRoutes() []string { return slices.Clone(placementUsageRoutes) }

func IsUIPlacementUsageRoute(pattern string) bool {
	return slices.Contains(placementUsageRoutes, pattern)
}

func init() { Routes = append(Routes, placementUsageRoutes...) }
