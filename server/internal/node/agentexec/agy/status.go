package agy

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// HookStatusReport carries the subset of an AGY hook report needed to decide
// whether a sticky OSC 7501 blocked status can be self-healed.
type HookStatusReport struct {
	conversation    string
	event           string
	settled         bool
	invocationSteps int
	at              time.Time
}

// NewHookStatusReport constructs a HookStatusReport value.
func NewHookStatusReport(conversation, event string, settled bool, invocationSteps int, at time.Time) HookStatusReport {
	return HookStatusReport{
		conversation:    conversation,
		event:           event,
		settled:         settled,
		invocationSteps: invocationSteps,
		at:              at,
	}
}

// SummaryStatusIdle reports whether an AGY conversation_summaries row indicates
// the conversation is completely idle.
func SummaryStatusIdle(status string, notIdle bool, err error) bool {
	return err == nil && !notIdle && (status == "CASCADE_RUN_STATUS_IDLE" || status == "IDLE" || status == "DONE")
}

// ReadSummaryStatus queries conversation_summaries.db in root for conversation's
// native run status using sqliteProgram. Missing rows or errors fail closed.
func ReadSummaryStatus(ctx context.Context, sqliteProgram func() (string, error), root, conversation string) (string, bool, error) {
	if sqliteProgram == nil {
		return "", true, exec.ErrNotFound
	}
	sqlite, err := sqliteProgram()
	if err != nil {
		return "", true, err
	}
	query := "SELECT status, not_fully_idle FROM conversation_summaries WHERE conversation_id = '" +
		strings.ReplaceAll(conversation, "'", "''") + "'"
	out, err := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-json", "-cmd", ".timeout 100",
		filepath.Join(root, "conversation_summaries.db"), query).Output()
	var rows []struct {
		Status       string `json:"status"`
		NotFullyIdle *int   `json:"not_fully_idle"`
	}
	if err != nil {
		return "", true, err
	}
	if err = json.Unmarshal(out, &rows); err != nil || len(rows) != 1 || rows[0].NotFullyIdle == nil {
		return "", true, err
	}
	return rows[0].Status, *rows[0].NotFullyIdle != 0, nil
}

// SelfHealScreenReady reports whether a fresh terminal screen shows an idle AGY
// prompt with no permission dialog, option picker, cancel hint, or start notice.
func SelfHealScreenReady(text string) bool {
	plain := screen.Plain(text)
	lower := strings.ToLower(plain)
	if screen.ParseDialog(plain) != nil || screen.Choosing(plain) ||
		strings.Contains(lower, "allow ") || strings.Contains(lower, "esc to cancel") ||
		panebind.StartNotice(plain) {
		return false
	}
	if panebind.InputReady(plain) {
		return true
	}
	rows := strings.Split(strings.ReplaceAll(plain, "\r\n", "\n"), "\n")
	n := len(rows)
	for n > 0 && strings.TrimSpace(screen.Plain(rows[n-1])) == "" {
		n--
	}
	if n == 0 {
		return false
	}
	prompt := strings.TrimSpace(rows[n-1])
	return prompt == "❯" || prompt == ">"
}

// SelfHealBlocked reconciles a sticky OSC 7501 blocked status only when hooks,
// native summary DB, and a fresh terminal screen all independently agree.
func SelfHealBlocked(
	ctx context.Context,
	paneID, conversation string,
	report HookStatusReport,
	blockedSince time.Time,
	summaryIdle func(context.Context, string) bool,
	readScreen func(context.Context, string) (string, error),
	unchanged func() bool,
) string {
	settled := report.event == "Stop" && report.settled
	advanced := report.event == "PreInvocation" && report.invocationSteps > 0 && report.at.After(blockedSince)
	if host.ParsePane(paneID).Kind != host.HerdrCore || !bgUUIDRe.MatchString(conversation) ||
		conversation != report.conversation || (!settled && !advanced) {
		return ""
	}
	if summaryIdle == nil || !summaryIdle(ctx, conversation) {
		return ""
	}
	if readScreen == nil {
		return ""
	}
	text, err := readScreen(ctx, paneID)
	if err != nil || !SelfHealScreenReady(text) {
		return ""
	}
	if unchanged != nil && !unchanged() {
		return ""
	}
	if settled {
		return proto.StatusDone
	}
	return proto.StatusIdle
}

// ResolveLiveStatus determines an AGY pane's live status, self-healing sticky
// blocked states before applying the recent-send working overlay.
func ResolveLiveStatus(agentStatus string, recentWorkSent bool, selfHeal func() string, clearBlocked func()) string {
	if agentStatus == proto.StatusBlocked {
		healed := ""
		if selfHeal != nil {
			healed = selfHeal()
		}
		if healed == "" {
			return proto.StatusBlocked // A recent send never hides an unverified permission dialog.
		}
		agentStatus = healed
	} else if clearBlocked != nil {
		clearBlocked()
	}
	if recentWorkSent {
		return proto.StatusWorking
	}
	return agentStatus
}
