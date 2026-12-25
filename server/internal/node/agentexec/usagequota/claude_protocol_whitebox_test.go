package usagequota

import (
	"bufio"
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestFormatSnapshotSanitizesContaminatedClaudeDetails pins direct FormatSnapshot sanitization even
// when dedupeClaudeUsage returns early with no CLI entry (migrated from internal/node/usagewindows_claude_test.go).
func TestFormatSnapshotSanitizesContaminatedClaudeDetails(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	r5 := now.Add(2 * time.Hour)
	legacy := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 22, ResetsAt: &r5}},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com"},
		},
	}
	snap := FormatSnapshot(maps.Clone(legacy), now, now)
	if len(snap.Accounts) != 1 || snap.Accounts[0].Plan != "" || snap.Accounts[0].Name != "Claude" ||
		snap.Accounts[0].Details == nil || snap.Accounts[0].Details.Email != "other@example.com" {
		t.Fatalf("FormatSnapshot did not sanitize contaminated named seat: %+v", snap.Accounts)
	}
}

func TestClaudeUsageEnvAndControlProtocol(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"CLAUDECODE=1",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CONFIG_DIR=/stale",
		"HTTPS_PROXY=http://proxy.example:8080",
	}
	defaultEnv := ClaudeUsageEnv(base, "")
	if !slices.Equal(defaultEnv, []string{"PATH=/usr/bin", "HTTPS_PROXY=http://proxy.example:8080"}) {
		t.Fatalf("default ClaudeUsageEnv = %v", defaultEnv)
	}
	customEnv := ClaudeUsageEnv(base, "/home/u/.claude-work")
	if !slices.Equal(customEnv, []string{"PATH=/usr/bin", "HTTPS_PROXY=http://proxy.example:8080", "CLAUDE_CONFIG_DIR=/home/u/.claude-work"}) {
		t.Fatalf("custom ClaudeUsageEnv = %v", customEnv)
	}

	// Shell framing script unsets CLAUDE_CONFIG_DIR for default dir and exports quoted dir for custom dir.
	defaultScript := ClaudeUsageShellScript("", false, func(s string) string { return "'" + s + "'" })
	if !strings.Contains(defaultScript, claudeUsageBeginMarker) || !strings.Contains(defaultScript, "unset CLAUDE_CONFIG_DIR;") || strings.Contains(defaultScript, ClaudeUsageEndMarker) {
		t.Fatalf("default script = %q", defaultScript)
	}
	customScript := ClaudeUsageShellScript("/tmp/claude dir", true, func(s string) string { return "'" + s + "'" })
	if !strings.Contains(customScript, "export CLAUDE_CONFIG_DIR='/tmp/claude dir';") || !strings.Contains(customScript, ClaudeUsageEndMarker) {
		t.Fatalf("custom script = %q", customScript)
	}

	// SendClaudeControl parses matching control_response, ignoring non-matching lines and classifying unsupported errors.
	var sent bytes.Buffer
	respLines := strings.Join([]string{
		"rc banner line",
		`{"type":"control_response","response":{"subtype":"success","request_id":"other","response":{"ignored":true}}}`,
		`{"type":"control_response","response":{"subtype":"success","request_id":"2","response":{"rate_limits_available":true}}}`,
	}, "\n") + "\n"
	raw, err := SendClaudeControl(&sent, bufio.NewReader(strings.NewReader(respLines)), "2", NewClaudeControlRequest("get_usage", true))
	if err != nil || string(raw) != `{"rate_limits_available":true}` {
		t.Fatalf("SendClaudeControl success = %s, %v", string(raw), err)
	}
	if !strings.Contains(sent.String(), `"subtype":"get_usage"`) || !strings.Contains(sent.String(), `"skip_behaviors":true`) {
		t.Fatalf("unexpected request payload: %s", sent.String())
	}

	unsupportedLines := `{"type":"control_response","response":{"subtype":"error","request_id":"2","error":"Unknown request subtype: get_usage"}}` + "\n"
	_, err = SendClaudeControl(&bytes.Buffer{}, bufio.NewReader(strings.NewReader(unsupportedLines)), "2", NewClaudeControlRequest("get_usage", true))
	if !errors.Is(err, ErrClaudeControlUnsupported) {
		t.Fatalf("unsupported error = %v, want ErrClaudeControlUnsupported", err)
	}

	hardErrLines := `{"type":"control_response","response":{"subtype":"error","request_id":"2","error":"internal crash"}}` + "\n"
	_, err = SendClaudeControl(&bytes.Buffer{}, bufio.NewReader(strings.NewReader(hardErrLines)), "2", NewClaudeControlRequest("get_usage", true))
	if err == nil || errors.Is(err, ErrClaudeControlUnsupported) {
		t.Fatalf("hard error = %v, want non-unsupported error", err)
	}
}
