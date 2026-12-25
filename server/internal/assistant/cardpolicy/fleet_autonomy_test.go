package cardpolicy

import (
	"errors"
	"testing"
)

func TestFleetCallerEligibleFailClosed(t *testing.T) {
	base := FleetCallerInput{
		enabled:   true,
		machineID: "box",
		sessionID: "sess-1",
	}
	if !FleetCallerEligible(base) {
		t.Fatal("expected clean confirmed interactive owner call to be eligible")
	}

	cases := []struct {
		name string
		edit func(*FleetCallerInput)
	}{
		{"switch off", func(in *FleetCallerInput) { in.enabled = false }},
		{"empty machine", func(in *FleetCallerInput) { in.machineID = "" }},
		{"empty session", func(in *FleetCallerInput) { in.sessionID = "" }},
		{"pending or unknown trust", func(in *FleetCallerInput) { in.machineTrustErr = errors.New("pending") }},
		{"unattended", func(in *FleetCallerInput) { in.unattended = true }},
		{"guest", func(in *FleetCallerInput) { in.guest = true }},
		{"inbox", func(in *FleetCallerInput) { in.inbox = true }},
		{"aside", func(in *FleetCallerInput) { in.aside = true }},
		{"meeting", func(in *FleetCallerInput) { in.meeting = true }},
		{"health space", func(in *FleetCallerInput) { in.space = "health" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.edit(&in)
			if FleetCallerEligible(in) {
				t.Fatalf("expected %s to fail closed", tc.name)
			}
		})
	}
}

func TestValidFleetTaskDir(t *testing.T) {
	const home = "/home/dev"
	const realHome = "/srv/home/dev"

	allowed := []string{
		"/home/dev/code/project",
		"~/code/project",
		"/tmp/worktree-1",
		"/var/folders/ab/cd/T/work",
		"/home/dev/repo/pkg/.config",
		`C:\Users\dev\code\project`,
	}
	for _, dir := range allowed {
		if !ValidFleetTaskDir(dir, home, realHome) {
			t.Errorf("expected %q to be allowed", dir)
		}
	}

	blocked := []string{
		"",
		"relative/path",
		"/",
		"/etc",
		"/etc/ssh",
		"/proc/1",
		"/sys/kernel",
		"/dev",
		"/root",
		"/system/library",
		"/LIBRARY/Caches",
		"/Etc/ssh",
		"~",
		"~/.ssh",
		"~/.ssh/keys",
		"~/.persona",
		"~/.persona/managers/assistant",
		"~/.lark-cli",
		"~/.config",
		"~/.config/lark-cli",
		"~/.gnupg",
		"~/.aws",
		"~/.kube",
		"/home/dev/.ssh",
		"/home/dev/.persona/data",
		"/home/dev/.lark-cli/tokens",
		"/home/dev/.config",
		"/home/dev/code/../../dev/.ssh",
		"/srv/home/dev/.config/secret",
		"/Users/dev/.ssh",
		"/Users/dev/.config",
		"/tmp/foo/.persona/state",
		`C:\`,
		`C:\Users\dev\.ssh`,
		`C:\Users\dev\.persona`,
		`C:\Users\dev\.config`,
		`C:\Windows\System32`,
	}
	for _, dir := range blocked {
		if ValidFleetTaskDir(dir, home, realHome) {
			t.Errorf("expected %q to be blocked", dir)
		}
	}
}

func TestInternalWatchEligible(t *testing.T) {
	if !InternalWatchEligible(true, "", "", "notify") {
		t.Fatal("expected notify watch in personal domain to be eligible")
	}
	if !InternalWatchEligible(true, "", "", "wake") {
		t.Fatal("expected wake watch in personal domain to be eligible")
	}
	if InternalWatchEligible(false, "", "", "notify") {
		t.Fatal("expected ineligible caller to be denied")
	}
	if InternalWatchEligible(true, "health", "", "notify") || InternalWatchEligible(true, "", "health", "notify") {
		t.Fatal("expected space watch to be denied")
	}
	if InternalWatchEligible(true, "", "", "webhook") || InternalWatchEligible(true, "", "", "") {
		t.Fatal("expected non-readonly watch action to be denied")
	}
}
