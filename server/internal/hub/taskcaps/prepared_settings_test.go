package taskcaps

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPreparedSettingAutonomousEligiblePermissionTierEscalation(t *testing.T) {
	denied := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "permission_tier_single_bypass",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"Assistant.Permission_Tier","value":" bypassPermissions "}`),
			},
		},
		{
			name: "permission_tier_single_autonomous_alias",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"autonomous"}`),
			},
		},
		{
			name: "permission_tier_hidden_in_after",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"auto","after":"bypassPermissions"}`),
			},
		},
		{
			name: "permission_tier_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.permission_tier","value":"bypassPermissions"}]}`),
			},
		},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			if PreparedSettingAutonomousEligible(tc.ix) {
				t.Fatalf("expected %s to be denied by hub secondary gate", tc.name)
			}
		})
	}

	// Downgrading permission_tier to default or auto remains allowed by the secondary payload check.
	for _, val := range []string{"default", "auto"} {
		ix := proto.Interaction{
			Kind: proto.IxPermission, ToolName: "persona_settings",
			ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"` + val + `"}`),
		}
		if !PreparedSettingAutonomousEligible(ix) {
			t.Fatalf("expected downgrade to %s to pass hub secondary payload check", val)
		}
	}
}
