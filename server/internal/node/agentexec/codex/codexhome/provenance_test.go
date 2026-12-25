package codexhome

import (
	"slices"
	"strings"
	"testing"
)

func TestRestoreDiscoveredTellsAnEchoFromConfiguration(t *testing.T) {
	canonical := func(raw string) string { return strings.Replace(raw, "~", "/home/me", 1) }
	for _, tc := range []struct {
		name       string
		configured []string
		discovered []string
		handed     bool
		auto       []string
		raw        string
		want       bool
	}{
		{name: "marked by the hub", auto: []string{"/home/me/x"}, raw: "/home/me/x", want: true},
		{name: "no marker before the handoff", discovered: []string{"/home/me/x"}, raw: "/home/me/x"},
		{name: "no marker after the handoff", discovered: []string{"/home/me/x"}, handed: true, raw: "/home/me/x", want: true},
		{name: "unknown home", handed: true, raw: "/home/me/x"},
		{name: "configured under another spelling", auto: []string{"/home/me/x"}, handed: true, raw: "~/x"},
		{name: "already configured here", configured: []string{"/home/me/x"}, auto: []string{"/home/me/x"}, handed: true, raw: "/home/me/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configured, discovered := map[string]bool{}, map[string]bool{}
			for _, home := range tc.configured {
				configured[home] = true
			}
			for _, home := range tc.discovered {
				discovered[home] = true
			}
			echo := RestoreDiscovered(configured, discovered, tc.handed, tc.auto, canonical)
			if got := echo(tc.raw, canonical(tc.raw)); got != tc.want {
				t.Fatalf("echo = %t, want %t", got, tc.want)
			}
		})
	}
	if got := DiscoveredIn([]string{"a", "b"}, map[string]bool{"b": true, "gone": true}); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("discovered homes = %v", got)
	}
}
