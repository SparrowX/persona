package taskapp

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// CodexRouteNoticeKey is the i18n key for the Codex effort terminal fallback notice.
const CodexRouteNoticeKey = "assistant-tasks.codex_effort_terminal"

// CodexRouteNoticeFeedID returns the deterministic deduplication feed ID for a Codex route notice.
func CodexRouteNoticeFeedID(conversation, todoID string) string {
	sum := sha256.Sum256([]byte(conversation + "\x00" + todoID))
	return fmt.Sprintf("feed_codex_effort_%x", sum[:16])
}

// IsCodexRouteNoticeText reports whether text matches the hub's Codex terminal
// fallback notice in any supported language.
func IsCodexRouteNoticeText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return slices.ContainsFunc(i18n.Langs, func(lang i18n.Lang) bool {
		return trimmed == i18n.T(lang, CodexRouteNoticeKey)
	})
}

// IsCodexRouteProgress reports whether a progress record with kind and text is a
// legacy Codex terminal fallback notice previously stored in Supervision.Progress.
func IsCodexRouteProgress(kind, text string) bool {
	return kind == "progress" && IsCodexRouteNoticeText(text)
}

// IsLegacyCodexReportFeed reports whether a stored feed report item represents a
// legacy Codex terminal fallback notice that should be presented as a notice.
func IsLegacyCodexReportFeed(kind, ref string, body json.RawMessage) bool {
	if kind != "report" || ref == "" {
		return false
	}
	var report struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	return json.Unmarshal(body, &report) == nil && report.Kind == "progress" && IsCodexRouteNoticeText(report.Text)
}
