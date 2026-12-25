package transcript

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxServerRestartBackfillPages bounds how many earlier pages ResolveNeutralServerRestart
	// loads when verifying that nothing was running before a trailing server-restart notice.
	MaxServerRestartBackfillPages = 12

	serverRestartFullPrefix   = "all your subagents and background tasks have been stopped due to server restart"
	serverRestartBGOnlyPrefix = "all your background tasks have been stopped due to server restart"
	bgTaskStartPrefix         = "Tool is running as a background task with task id:"
	bgEmptyTaskList           = "No background tasks are currently running."
	serverRestartKillSkew     = 5 * time.Second
)

var (
	restartUUIDExactRe        = lazyre.New(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	restartSubagentHeaderRe   = lazyre.New(`(?i)^Created the following (?:([1-9][0-9]*) )?subagents?:\s*`)
	restartSubagentFooterRe   = lazyre.New(`(?i)\r?\nThe subagents? will send you a message[\s\S]*$`)
	restartTaskStatusRe       = lazyre.New(`^Task:\s*(\S+)\r?\nStatus:\s*([A-Za-z_]+)(?:\r?\n|$)`)
	restartEmptySubagentRe    = lazyre.New(`^You have 0 active subagent\(s\):(?:\s*\[\])?$`)
	restartDoneErrorPrefixRe  = lazyre.New(`(?i)^(?:error:|failed to\b)`)
	restartSentMessageRe      = lazyre.New(`(?i)^Message sent to (?:"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"|([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}))\.?$`)
	restartSentZeroRe         = lazyre.New(`(?i)^Message sent to 0(?: of [1-9][0-9]*)? subagents?\b`)
	restartSentChildrenRe     = lazyre.New(`(?is)^Message sent to ([1-9][0-9]*)(?: of [1-9][0-9]*)? subagents?:\s*([^.\r\n]+)(?:\.(?:\s+Failed to deliver to [\s\S]*)?)?$`)
	restartShortTaskIDRe      = lazyre.New(`^task-[0-9]+$`)
	restartShortKillFailureRe = lazyre.New(`(?i)\b(?:not found|no such task|does not exist|doesn't exist|unknown task|invalid task|unable to kill|cannot kill|can't kill|could not kill|couldn't kill|kill failed|failed to|error killing)\b|^(?:error|failed)\b`)
	restartEmbeddedUUIDRe     = lazyre.New(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	restartGenericHeaderRe    = lazyre.New(`^(?:(?:Created|Completed) At: [^\r\n]*(?:\r?\n|$))+`)
	restartOutputHeaderRe     = lazyre.New(`(?i)^Output:\r?\n`)
)

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func matchServerRestartPrefix(raw string) (matched bool, full bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if rest, ok := strings.CutPrefix(lower, "[notice]"); ok {
		lower = strings.TrimSpace(rest)
	}
	if rest, ok := strings.CutPrefix(lower, serverRestartFullPrefix); ok && (rest == "" || !isWordByte(rest[0])) {
		return true, true
	}
	if rest, ok := strings.CutPrefix(lower, serverRestartBGOnlyPrefix); ok && (rest == "" || !isWordByte(rest[0])) {
		return true, false
	}
	return false, false
}

// IsServerRestartNotice reports whether it is a runtime server-restart notice
// (role="system", kind="notice", no wake/injection/tool metadata, and either no
// Task note or a plain kind="task" note with empty TaskID/Status/ToolUseID/ExitCode
// whose text/title/detail all match the server-restart prefix at a word boundary).
// Other system notices (sub-agent errors, 30m idle warnings, user force cancellation,
// real task/sub-agent receipts) return false.
func IsServerRestartNotice(it proto.Item) bool {
	if it.Role != "system" || it.Kind != proto.KindNotice || it.Wake || it.Injected != nil || it.ToolUseID != "" || it.ToolName != "" {
		return false
	}
	ok, _ := matchServerRestartPrefix(it.Text)
	if !ok {
		return false
	}
	if it.Task == nil {
		return true
	}
	if it.Task.Kind != "task" || it.Task.TaskID != "" || it.Task.Status != "" || it.Task.ToolUseID != "" || it.Task.ExitCode != nil {
		return false
	}
	if it.Task.Title != "" {
		if ok, _ := matchServerRestartPrefix(it.Task.Title); !ok {
			return false
		}
	}
	if it.Task.Detail != "" {
		if ok, _ := matchServerRestartPrefix(it.Task.Detail); !ok {
			return false
		}
	}
	return true
}

func isFullServerRestartNotice(it proto.Item) bool {
	_, full := matchServerRestartPrefix(it.Text)
	return full
}

// trailingServerRestartAfterTurnEnd scans the tail of items for server-restart notices
// separated from the latest turn close (turn_duration or InterruptedNotice) only by
// compaction metadata and other server-restart notices. Returns the indices (oldest first),
// the closed turn's timestamp, and the latest trailing restart notice's timestamp.
func trailingServerRestartAfterTurnEnd(items []proto.Item) (indices []int, turnEndAt, restartAt time.Time) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration", it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			if len(indices) == 0 {
				return nil, time.Time{}, time.Time{}
			}
			slices.Reverse(indices)
			return indices, it.TS, restartAt
		case IsServerRestartNotice(it):
			indices = append(indices, i)
			if it.TS.After(restartAt) {
				restartAt = it.TS
			}
		default:
			if meta, _ := IsCompactionMetaItem(it); meta {
				continue
			}
			return nil, time.Time{}, time.Time{}
		}
	}
	return nil, time.Time{}, time.Time{}
}

// HasTrailingServerRestartNoticeAfterTurnEnd reports whether items ends in a closed turn
// followed only by one or more server-restart notices and optional compaction metadata.
func HasTrailingServerRestartNoticeAfterTurnEnd(items []proto.Item) bool {
	indices, _, _ := trailingServerRestartAfterTurnEnd(items)
	return len(indices) > 0
}

func isTerminalTaskStatus(status string) bool {
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(status)), "cortex_step_status_")
	switch norm {
	case "completed", "failed", "stopped", "killed", "canceled", "cancelled", "done", "error", "finished":
		return true
	}
	return false
}

func deleteRunningTask(runningTasks, launched map[string]bool, id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if runningTasks[id] {
		delete(runningTasks, id)
		return
	}
	if !restartShortTaskIDRe.MatchString(id) {
		return
	}
	suffix := "/" + id
	match := ""
	for k := range launched { // ended ones too: a short ID that names one of them names no other
		if k == id || strings.HasSuffix(k, suffix) {
			if match != "" {
				return // ambiguous short ID across multiple launched tasks: fail closed
			}
			match = k
		}
	}
	if match != "" {
		delete(runningTasks, match)
	}
}

func stripGenericHeaders(text string) string {
	s := strings.TrimSpace(restartGenericHeaderRe.ReplaceAllString(strings.TrimSpace(text), ""))
	return strings.TrimSpace(restartOutputHeaderRe.ReplaceAllString(s, ""))
}

func cutBackgroundTaskStart(out string) (string, bool) {
	rest, ok := strings.CutPrefix(out, bgTaskStartPrefix)
	if !ok {
		return "", false
	}
	line, _, _ := strings.Cut(strings.TrimSpace(rest), "\n")
	return strings.TrimSpace(line), true
}

// parseSubagentLaunchIDs parses every conversationId from a singular or plural sub-agent launch
// receipt ("Created the following [N] subagent(s):\n{...}|[...]"). It returns (nil, true, false)
// whenever the output looks like a launch receipt that was truncated, unparseable, missing a
// valid UUID, or shorter than an explicit header count N, so callers fail closed.
func parseSubagentLaunchIDs(out string, fullSize int, wasSubagentCall, isErr bool) (ids []string, isLaunch, ok bool) {
	headerLoc := restartSubagentHeaderRe.FindStringSubmatchIndex(out)
	if headerLoc == nil {
		if wasSubagentCall && !isErr && (strings.Contains(out, `"conversationId"`) ||
			strings.Contains(out, "The subagent will send you a message") ||
			strings.Contains(out, "The subagents will send you a message") ||
			strings.Contains(out, "The tool's output was truncated") ||
			fullSize > 0) {
			return nil, true, false
		}
		return nil, false, false
	}
	if fullSize > 0 || strings.Contains(out, "The tool's output was truncated") {
		return nil, true, false
	}
	expectedMin := 1
	if headerLoc[2] >= 0 && headerLoc[3] > headerLoc[2] {
		if n, err := strconv.Atoi(out[headerLoc[2]:headerLoc[3]]); err == nil && n > 0 {
			expectedMin = n
		}
	}
	payload := strings.TrimSpace(restartSubagentFooterRe.ReplaceAllString(out[headerLoc[1]:], ""))
	if payload == "" {
		return nil, true, false
	}
	type subEntry struct {
		ConversationID string `json:"conversationId"`
	}
	var entries []subEntry
	if strings.HasPrefix(payload, "[") {
		if err := json.Unmarshal([]byte(payload), &entries); err != nil {
			return nil, true, false
		}
	} else {
		var one subEntry
		if err := json.Unmarshal([]byte(payload), &one); err != nil {
			return nil, true, false
		}
		entries = []subEntry{one}
	}
	if len(entries) < expectedMin {
		return nil, true, false
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		id := strings.ToLower(strings.TrimSpace(e.ConversationID))
		if !restartUUIDExactRe.MatchString(id) {
			return nil, true, false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) < expectedMin {
		return nil, true, false
	}
	return ids, true, true
}

type restartManageCall struct {
	name      string
	action    string
	taskID    string
	convIDs   []string
	recipient string
	children  bool
}

func decodeToolInputMap(raw any) map[string]any {
	if raw == nil {
		return nil
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	var b []byte
	switch v := raw.(type) {
	case json.RawMessage:
		b = v
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		var err error
		b, err = json.Marshal(v)
		if err != nil {
			return nil
		}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func inputString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, `"`) {
		var decoded string
		if json.Unmarshal([]byte(s), &decoded) == nil {
			s = strings.TrimSpace(decoded)
		}
	}
	return s
}

func inputStringSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, el := range v {
			if s, ok := el.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		if json.Unmarshal([]byte(v), &out) == nil {
			return out
		}
	}
	return nil
}

func hasTurnEndBetween(items []proto.Item, start, end int) bool {
	for i := start + 1; i < end; i++ {
		if items[i].Kind == "turn_duration" || items[i].Kind == proto.KindNotice && items[i].Text == InterruptedNotice {
			return true
		}
	}
	return false
}

// neutralServerRestartComplete reports whether fullItems[idx] is a server-restart notice
// that arrived when no background task or sub-agent launched earlier in fullItems was still
// running. The caller must already have verified that fullItems starts at the beginning of
// the session transcript.
func neutralServerRestartComplete(fullItems []proto.Item, idx int) bool {
	if idx < 0 || idx >= len(fullItems) || !IsServerRestartNotice(fullItems[idx]) {
		return false
	}
	runningTasks := map[string]bool{}
	launched := map[string]bool{}
	runningAgents := map[string]bool{}
	pendingSubagentCalls := map[string]bool{}
	manageCalls := map[string]restartManageCall{}
	unknownTask := false
	unknownAgent := false

	for i := range idx {
		it := fullItems[i]
		switch {
		case it.Kind == proto.KindToolUse:
			name := strings.TrimPrefix(strings.TrimSpace(it.ToolName), "default_api:")
			switch name {
			case "invoke_subagent", "Agent":
				if it.ToolUseID != "" {
					pendingSubagentCalls[it.ToolUseID] = true
				}
			case "manage_task":
				if it.ToolUseID != "" {
					m := decodeToolInputMap(it.ToolInput)
					manageCalls[it.ToolUseID] = restartManageCall{
						name:   name,
						action: strings.ToLower(inputString(m, "Action")),
						taskID: inputString(m, "TaskId"),
					}
				}
			case "manage_subagents":
				if it.ToolUseID != "" {
					m := decodeToolInputMap(it.ToolInput)
					manageCalls[it.ToolUseID] = restartManageCall{
						name:    name,
						action:  strings.ToLower(inputString(m, "Action")),
						convIDs: inputStringSlice(m, "ConversationIds"),
					}
				}
			case "send_message":
				if it.ToolUseID != "" {
					m := decodeToolInputMap(it.ToolInput)
					rec := strings.ToLower(inputString(m, "Recipient"))
					switch {
					case rec == "@children":
						manageCalls[it.ToolUseID] = restartManageCall{name: name, children: true}
					case restartUUIDExactRe.MatchString(rec):
						manageCalls[it.ToolUseID] = restartManageCall{name: name, recipient: rec}
					}
				}
			}

		case it.Kind == proto.KindToolResult:
			out := stripGenericHeaders(it.Text)
			if taskID, ok := cutBackgroundTaskStart(out); ok {
				if taskID != "" {
					runningTasks[taskID] = true
					launched[taskID] = true
				} else {
					unknownTask = true
				}
			}

			wasSubagent := it.ToolUseID != "" && pendingSubagentCalls[it.ToolUseID]
			if wasSubagent {
				delete(pendingSubagentCalls, it.ToolUseID)
			}
			isErr := it.IsError || restartDoneErrorPrefixRe.MatchString(out)
			if subIDs, isLaunch, ok := parseSubagentLaunchIDs(out, it.FullSize, wasSubagent, isErr); isLaunch {
				if !ok {
					unknownAgent = true
				} else {
					for _, id := range subIDs {
						runningAgents[id] = true
					}
				}
			}

			truncated := it.FullSize > 0 || strings.Contains(out, "The tool's output was truncated")
			parsedChildren := false
			if !isErr {
				if m := restartSentMessageRe.FindStringSubmatch(out); m != nil {
					if id := strings.ToLower(m[1] + m[2]); id != "" {
						runningAgents[id] = true
					}
				} else if m := restartSentChildrenRe.FindStringSubmatch(out); m != nil {
					parsedChildren = true
					expected, _ := strconv.Atoi(m[1])
					seenIDs := map[string]bool{}
					for _, id := range restartEmbeddedUUIDRe.FindAllString(m[2], -1) {
						low := strings.ToLower(id)
						seenIDs[low] = true
						runningAgents[low] = true
					}
					if truncated || len(seenIDs) < expected {
						unknownAgent = true
					}
				}
			}

			if out == bgEmptyTaskList {
				clear(runningTasks)
				unknownTask = false
			}
			if restartEmptySubagentRe.MatchString(out) {
				clear(runningAgents)
				unknownAgent = false
			}
			if m := restartTaskStatusRe.FindStringSubmatch(out); m != nil && isTerminalTaskStatus(m[2]) {
				// Any tool can print these two lines; a short ID counts only as the answer to manage_task(status) for it.
				id, mc := strings.TrimSpace(m[1]), manageCalls[it.ToolUseID]
				if !restartShortTaskIDRe.MatchString(id) {
					deleteRunningTask(runningTasks, launched, id)
				} else if !isErr && mc.name == "manage_task" && mc.action == "status" {
					if mc.taskID == id {
						deleteRunningTask(runningTasks, launched, id)
					} else if strings.HasSuffix(mc.taskID, "/"+id) {
						deleteRunningTask(runningTasks, launched, mc.taskID)
					}
				}
			}
			if it.ToolUseID != "" {
				if mc, ok := manageCalls[it.ToolUseID]; ok {
					delete(manageCalls, it.ToolUseID)
					if !isErr {
						switch {
						case mc.name == "manage_task" && mc.action == "kill" && mc.taskID != "":
							if !restartShortTaskIDRe.MatchString(mc.taskID) || (!truncated && out != "" && !restartShortKillFailureRe.MatchString(out)) {
								deleteRunningTask(runningTasks, launched, mc.taskID)
							}
						case mc.name == "manage_subagents" && mc.action == "kill_all":
							clear(runningAgents)
							unknownAgent = false
						case mc.name == "manage_subagents" && mc.action == "kill":
							for _, id := range mc.convIDs {
								delete(runningAgents, strings.ToLower(strings.TrimSpace(id)))
							}
						case mc.name == "send_message" && mc.recipient != "":
							runningAgents[mc.recipient] = true
						case mc.name == "send_message" && mc.children:
							if !parsedChildren && (truncated || !restartSentZeroRe.MatchString(out)) {
								unknownAgent = true
							}
						}
					}
				}
			}

		case it.Task != nil:
			if IsServerRestartNotice(it) {
				if hasTurnEndBetween(fullItems, i, idx) {
					clear(runningTasks)
					unknownTask = false
					if isFullServerRestartNotice(it) {
						clear(runningAgents)
						unknownAgent = false
					}
				}
			} else if it.Task.Kind == "task" && it.Task.TaskID != "" && isTerminalTaskStatus(it.Task.Status) {
				deleteRunningTask(runningTasks, launched, it.Task.TaskID)
			} else if it.Task.Kind == "agent" && it.Task.TaskID != "" && isTerminalTaskStatus(it.Task.Status) {
				delete(runningAgents, strings.ToLower(it.Task.TaskID))
			}
		}
	}

	return len(runningTasks) == 0 && len(runningAgents) == 0 && len(pendingSubagentCalls) == 0 && !unknownTask && !unknownAgent
}

// RowKilledByServerRestart reports whether row's runtime metadata shows active work or
// a background task killed at/after the closed turn when items carries a trailing
// server-restart notice. A task killed strictly before the closed turn (e.g. explicitly
// stopped by the agent mid-turn) does not trigger this guard.
func RowKilledByServerRestart(row proto.Session, items []proto.Item) bool {
	indices, turnEndAt, restartAt := trailingServerRestartAfterTurnEnd(items)
	if len(indices) == 0 {
		return false
	}
	if row.BlockingBackgroundCount() > 0 {
		return true
	}
	for _, sub := range row.Subagents {
		if sub.Running {
			return true
		}
	}
	for _, b := range row.BackgroundEnded() {
		if b.Status != proto.BackgroundTaskStatusKilled {
			continue
		}
		if b.EndedAt == nil || b.EndedAt.IsZero() {
			return true
		}
		if !turnEndAt.IsZero() {
			if !b.EndedAt.Before(turnEndAt) {
				return true
			}
			continue
		}
		if !restartAt.IsZero() {
			diff := b.EndedAt.Sub(restartAt)
			if diff < 0 {
				diff = -diff
			}
			if diff <= serverRestartKillSkew {
				return true
			}
		}
	}
	return false
}

// ResolveNeutralServerRestart decides once at transcript read time whether trailing
// server-restart notice(s) after a closed turn can be dropped.
//
// When pageItems does not end in a closed turn followed by a server-restart notice
// (with optional compaction metadata), it returns pageItems immediately with no extra
// reads. Otherwise, it checks row (if provided), loads earlier pages via loadBefore
// until the start of the transcript is reached (bounded by MaxServerRestartBackfillPages),
// verifies that no background task or sub-agent was running when the restart arrived,
// and drops the trailing restart notice(s) from pageItems only when proved idle. Any
// load error, history change, page-limit hit, or uncertain state keeps pageItems intact.
func ResolveNeutralServerRestart(
	ctx context.Context,
	pageItems []proto.Item,
	hasMore bool,
	pageHistory string,
	row *proto.Session,
	loadBefore func(ctx context.Context, beforeSeq int) (items []proto.Item, hasMore bool, history string, err error),
) []proto.Item {
	pageIndices, _, _ := trailingServerRestartAfterTurnEnd(pageItems)
	if len(pageIndices) == 0 {
		return pageItems
	}
	if row != nil && RowKilledByServerRestart(*row, pageItems) {
		return pageItems
	}

	full := pageItems
	more := hasMore
	pagesLoaded := 0
	for len(full) > 0 && (more || full[0].Seq > 1) {
		beforeSeq := full[0].Seq
		if beforeSeq <= 1 {
			if !more {
				break
			}
			return pageItems // inconsistent paging: claims more before seq 1
		}
		if loadBefore == nil || pagesLoaded >= MaxServerRestartBackfillPages {
			return pageItems
		}
		earlier, earlierMore, earlierHistory, err := loadBefore(ctx, beforeSeq)
		if err != nil {
			return pageItems
		}
		if pageHistory != "" && earlierHistory != "" && earlierHistory != pageHistory {
			return pageItems
		}
		if len(earlier) == 0 {
			if earlierMore {
				return pageItems
			}
			more = false
			break
		}
		if earlier[0].Seq >= beforeSeq || earlier[len(earlier)-1].Seq >= beforeSeq {
			return pageItems
		}
		combined := make([]proto.Item, 0, len(earlier)+len(full))
		combined = append(combined, earlier...)
		combined = append(combined, full...)
		full = combined
		more = earlierMore
		pagesLoaded++
	}

	if row != nil && RowKilledByServerRestart(*row, full) {
		return pageItems
	}
	fullIndices, _, _ := trailingServerRestartAfterTurnEnd(full)
	if len(fullIndices) == 0 {
		return pageItems
	}
	for _, idx := range fullIndices {
		if !neutralServerRestartComplete(full, idx) {
			return pageItems
		}
	}

	drop := make(map[int]bool, len(pageIndices))
	for _, idx := range pageIndices {
		drop[idx] = true
	}
	out := make([]proto.Item, 0, len(pageItems)-len(pageIndices))
	for i, it := range pageItems {
		if !drop[i] {
			out = append(out, it)
		}
	}
	return out
}
