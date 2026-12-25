package assistantwire

import (
	"slices"
	"testing"
)

func TestUIPlacementUsageRoutesAreClassified(t *testing.T) {
	routes := UIPlacementUsageRoutes()
	if len(routes) != 8 {
		t.Fatalf("usage routes = %d, want 8 (four verbs on public and private)", len(routes))
	}
	for _, pattern := range routes {
		if !IsUIPlacementUsageRoute(pattern) {
			t.Fatalf("usage route not classified: %q", pattern)
		}
		if !slices.Contains(Routes, pattern) {
			t.Fatalf("usage route not registered in Routes: %q", pattern)
		}
	}
	// The ordinary layout routes and unrelated routes must not be treated as usage, so the
	// capability gate never applies to them.
	for _, pattern := range []string{
		"GET " + UIPlacementsPath,
		"PATCH " + UIPlacementsPath,
		"GET " + PrivateUIPlacementsPath,
		"PATCH " + PrivateUIPlacementsPath,
		"GET /api/v1/navigation",
		"GET /api/v1/navigation/placements/usage-bogus",
	} {
		if IsUIPlacementUsageRoute(pattern) {
			t.Fatalf("non-usage route classified as usage: %q", pattern)
		}
	}
}

func TestUIPlacementCapabilitiesIncludesUsageOnlyWhenNegotiated(t *testing.T) {
	withoutUsage := UIPlacementCapabilities([]string{CapabilityUIPlacementsV1})
	if slices.Contains(withoutUsage, CapabilityUIPlacementsUsageV1) {
		t.Fatalf("UIPlacementCapabilities without usage = %v, want %q omitted", withoutUsage, CapabilityUIPlacementsUsageV1)
	}
	withUsage := UIPlacementCapabilities([]string{CapabilityUIPlacementsV1, CapabilityUIPlacementsUsageV1})
	if !slices.Contains(withUsage, CapabilityUIPlacementsUsageV1) {
		t.Fatalf("UIPlacementCapabilities with usage = %v, want %q included", withUsage, CapabilityUIPlacementsUsageV1)
	}
}
