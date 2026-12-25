package claude

import (
	"encoding/json"
	"testing"
)

func rawPolicySettings(t *testing.T, m map[string]any) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodedEnv(t *testing.T, settings map[string]json.RawMessage) map[string]string {
	t.Helper()
	var env map[string]json.RawMessage
	if err := json.Unmarshal(settings["env"], &env); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, v := range env {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			t.Fatalf("%s is not a string: %v", k, err)
		}
		out[k] = s
	}
	return out
}

func TestC1ApplyPowerShellSettingsPolicy(t *testing.T) {
	t.Run("validates env object", func(t *testing.T) {
		err := ApplyPowerShellSettingsPolicy(rawPolicySettings(t, map[string]any{"env": "nope"}), "pwsh")
		if err == nil || err.Error() != "Claude settings.env must be an object" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("validates PATH type", func(t *testing.T) {
		err := ApplyPowerShellSettingsPolicy(rawPolicySettings(t, map[string]any{"env": map[string]any{"PATH": 42}}), "pwsh")
		if err == nil || err.Error() != "Claude settings PATH must be a string" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("pins policy and replaces PATH", func(t *testing.T) {
		settings := rawPolicySettings(t, map[string]any{"env": map[string]any{"Path": "/old/bin", "KEEP": "yes"}})
		if err := ApplyPowerShellSettingsPolicy(settings, "pwsh"); err != nil {
			t.Fatal(err)
		}
		var shell string
		if err := json.Unmarshal(settings["defaultShell"], &shell); err != nil || shell != "powershell" {
			t.Fatalf("defaultShell = %s, %v", shell, err)
		}
		env := decodedEnv(t, settings)
		if _, ok := env[PowerShellToolEnv]; !ok {
			t.Fatalf("tool env missing: %#v", env)
		}
		if _, ok := env["Path"]; ok {
			t.Fatal("case-insensitive old PATH key was not removed")
		}
		if path := env["PATH"]; path == "" {
			t.Fatalf("PATH = %q", path)
		}
		if env["KEEP"] != "yes" {
			t.Fatal("unrelated env entry lost")
		}
	})
}

func TestC1ApplyPowerShellStartSettingsForLauncher(t *testing.T) {
	for _, tc := range []struct {
		name           string
		launcher       string
		managed, local bool
		want           bool
	}{
		{name: "empty launcher", launcher: "", want: true},
		{name: "plain claude", launcher: "claude", want: true},
		{name: "managed gateway", launcher: "gw", managed: true, local: false, want: true},
		{name: "managed local wrapper", launcher: "local-wrap", managed: true, local: true, want: false},
		{name: "unmanaged opaque wrapper", launcher: "opaque-wrapper", managed: false, local: false, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApplyPowerShellStartSettingsForLauncher(tc.launcher, tc.managed, tc.local); got != tc.want {
				t.Fatalf("ApplyPowerShellStartSettingsForLauncher(%q, %v, %v) = %v, want %v", tc.launcher, tc.managed, tc.local, got, tc.want)
			}
		})
	}
}
