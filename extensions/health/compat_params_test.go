package main

import (
	"net/http"
	"testing"
)

// TestCompatArgsExactFieldMembership guards against substring allowlist
// matching: a typo that happens to be a substring of an allowed field must be
// rejected as an unknown parameter.
func TestCompatArgsExactFieldMembership(t *testing.T) {
	env := newX4Env(t)

	cases := []struct {
		name   string
		path   string
		action string
		args   map[string]any
	}{
		{
			name:   "intake amount typo amoun",
			path:   compatToolsIntakePath,
			action: "log",
			args:   map[string]any{"kind": "water", "amoun": 250},
		},
		{
			name:   "strength aliases typo alias",
			path:   compatToolsStrengthPath,
			action: "create",
			args:   map[string]any{"name": "Typed", "alias": []string{"one"}},
		},
		{
			name:   "intake kind typo kin",
			path:   compatToolsIntakePath,
			action: "log",
			args:   map[string]any{"kin": "water", "amount": 250},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, raw := x4Post(t, env.svc, tc.path, x4ToolBody(tc.action, tc.args, "conv-1"))
			if code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400; body=%s", code, raw)
			}
			if code2, _ := body["code"].(string); code2 != "invalid_params" {
				t.Fatalf("error code = %v, want invalid_params; body=%s", body["code"], raw)
			}
		})
	}

	// Exact allowed fields still decode and run.
	code, _, raw := x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("log", map[string]any{"kind": "water", "amount": 250}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("exact amount field code = %d, want 200: %s", code, raw)
	}
}
