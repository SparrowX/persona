package compat

import (
	"strings"
	"testing"
)

func TestParseClientToken(t *testing.T) {
	for _, value := range []string{"android/1.2.3", "ios/1.0-beta+1", "watch/2"} {
		platform, version := ParseClientToken(value)
		if platform+"/"+version != value {
			t.Fatalf("%q: got %q/%q", value, platform, version)
		}
	}
	for _, value := range []string{"", "android", "android/", "/1", "android/1/2", "android/1\nforged", "android/1 token=example", strings.Repeat("a", 129) + "/1"} {
		if platform, version := ParseClientToken(value); platform != "" || version != "" {
			t.Fatalf("accepted %q: %q/%q", value, platform, version)
		}
	}
}

func TestParseClientInstance(t *testing.T) {
	for _, value := range []string{"tab-1", "web.session_A+2", "018f2f62-6e4b-7a6f-b5c1-9c2f2d65a901"} {
		if got := ParseClientInstance(value); got != value {
			t.Fatalf("instance %q: %q", value, got)
		}
	}
	for _, value := range []string{"", "tab/1", "tab\nforged", "tab token=example", strings.Repeat("a", 129)} {
		if got := ParseClientInstance(value); got != "" {
			t.Fatalf("accepted instance %q: %q", value, got)
		}
	}
}

func TestParseClientBuild(t *testing.T) {
	const appleBuild int64 = 202612241200 // 12-digit UTC timestamp, above int32.
	if got := ParseClientBuild(" 202612241200 "); got != appleBuild {
		t.Fatalf("apple build: got %d, want %d", got, appleBuild)
	}
	for value, want := range map[string]int64{"0": 0, "100000": 100000, "999999": 999999} {
		if got := ParseClientBuild(value); got != want {
			t.Fatalf("build %q: got %d, want %d", value, got, want)
		}
	}
	for _, value := range []string{"abc", "-1", "1.2", "99999999999999999999999", "12x"} {
		if got := ParseClientBuild(value); got != 0 {
			t.Fatalf("accepted invalid build %q: %d", value, got)
		}
	}
}

func TestParseClientChannel(t *testing.T) {
	for value, want := range map[string]string{"beta": "beta", "stable": "stable", " release ": "release", "a.b_c-1": "a.b_c-1"} {
		if got := ParseClientChannel(value); got != want {
			t.Fatalf("channel %q: got %q, want %q", value, got, want)
		}
	}
	for _, value := range []string{"", "beta channel", "beta\x00", strings.Repeat("a", 33), "beta/other", "β"} {
		if got := ParseClientChannel(value); got != "" {
			t.Fatalf("accepted invalid channel %q: %q", value, got)
		}
	}
}
