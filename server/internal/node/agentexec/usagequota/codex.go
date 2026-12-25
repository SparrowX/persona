// Codex rollout rate-limit parsing. These functions read the token_count rate_limits payload that
// Codex writes into a rollout tail; the file tailing itself stays in the node root.

package usagequota

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// codexLimitSample is one token_count event's rate_limits.
type codexLimitSample struct {
	At               time.Time
	Plan             string
	Windows          []proto.UsageWindow
	Balance          *proto.UsageBalance
	CreditsAvailable bool
}

// CodexLimitSample is the exported alias of codexLimitSample for white-box tests outside the
// package; the node shim keeps its own field-shaped view.
type CodexLimitSample = codexLimitSample

// codexTailBytes is how much of a rollout's end is searched for the last token_count event.
const codexTailBytes = 512 << 10

// LastCodexSampleFromTail scans a rollout tail backward for the newest Codex-owned token_count
// rate_limits line. The caller is responsible for slicing the file's last codexTailBytes and
// removing the first (cut) line; the scan itself is the exact line walk the node used.
func LastCodexSampleFromTail(buf []byte) (CodexLimitSample, bool) {
	for end := len(buf); end > 0; {
		start := bytes.LastIndexByte(buf[:end], '\n') + 1
		if s, ok := parseCodexRateLimits(buf[start:end]); ok {
			return s, true
		}
		end = start - 1
	}
	return CodexLimitSample{}, false
}

// codexLimitWindow is the raw primary/secondary window of a Codex rate_limits payload.
type codexLimitWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes *int     `json:"window_minutes"`
	ResetsAt      *int64   `json:"resets_at"`
}

// CodexAccountName renders the display name for a Codex plan ("Codex" for an empty plan).
func CodexAccountName(plan string) string {
	if plan == "" {
		return "Codex"
	}
	if plan == "ent26" {
		return "Codex Enterprise"
	}
	return "Codex " + strings.ToUpper(plan[:1]) + plan[1:]
}

// appendCodexWindow appends one parsed Codex window when it carries a percentage and a positive
// length; an epoch-second reset is converted to UTC.
func appendCodexWindow(windows []proto.UsageWindow, usedPercent *float64, minutes *int, resetsAt *int64) []proto.UsageWindow {
	if usedPercent == nil || minutes == nil || *minutes <= 0 {
		return windows
	}
	win := proto.UsageWindow{Label: proto.WindowLabel(*minutes), WindowMinutes: *minutes, UsedPercent: ClampPercent(*usedPercent)}
	if resetsAt != nil && *resetsAt > 0 {
		t := time.Unix(*resetsAt, 0).UTC()
		win.ResetsAt = &t
	}
	return append(windows, win)
}

// A metered account without subscription windows reports a balance instead. Its displayed amount
// is independent of whether spending is allowed; never turn a zero balance into spendable credits.
func codexCredits(hasCredits, unlimited bool, raw json.RawMessage, spendControlReached *bool, hasWindows bool) (*proto.UsageBalance, bool) {
	if !hasCredits {
		return nil, false
	}
	allowed := spendControlReached == nil || !*spendControlReached
	if unlimited {
		return nil, allowed
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	var text string
	if trimmed[0] == '"' {
		if json.Unmarshal(trimmed, &text) != nil {
			return nil, false
		}
		text = strings.TrimSpace(text)
	} else {
		var num json.Number
		if json.Unmarshal(trimmed, &num) != nil {
			return nil, false
		}
		text = strings.TrimSpace(num.String())
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return nil, false
	}
	var balance *proto.UsageBalance
	if !hasWindows && len(text) <= 48 && !strings.HasPrefix(text, "-") && localUsageAmount.MatchString(text) {
		balance = &proto.UsageBalance{Amount: text, Currency: "Credits"}
	}
	return balance, allowed && v > 0
}

// parseCodexRateLimits reads one rollout line; ok only for a token_count event of Codex's own limit
// that carries at least one window with a length or a metered balance.
func parseCodexRateLimits(line []byte) (codexLimitSample, bool) {
	if !bytes.Contains(line, []byte(`"rate_limits"`)) {
		return codexLimitSample{}, false
	}
	var l struct {
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type       string `json:"type"`
			RateLimits *struct {
				LimitID   *string           `json:"limit_id"`
				PlanType  *string           `json:"plan_type"`
				Primary   *codexLimitWindow `json:"primary"`
				Secondary *codexLimitWindow `json:"secondary"`
				Credits   *struct {
					HasCredits bool            `json:"has_credits"`
					Unlimited  bool            `json:"unlimited"`
					Balance    json.RawMessage `json:"balance"`
				} `json:"credits"`
				SpendControlReached *bool `json:"spend_control_reached"`
			} `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &l) != nil || l.Payload.Type != "token_count" || l.Payload.RateLimits == nil {
		return codexLimitSample{}, false
	}
	rl := l.Payload.RateLimits
	if rl.LimitID != nil && *rl.LimitID != "" && *rl.LimitID != "codex" { // a model's own limit ("premium")
		return codexLimitSample{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return codexLimitSample{}, false
	}
	s := codexLimitSample{At: at}
	if rl.PlanType != nil {
		s.Plan = strings.ToLower(strings.TrimSpace(*rl.PlanType))
	}
	for _, w := range []*codexLimitWindow{rl.Primary, rl.Secondary} {
		if w != nil {
			s.Windows = appendCodexWindow(s.Windows, w.UsedPercent, w.WindowMinutes, w.ResetsAt)
		}
	}
	if c := rl.Credits; c != nil {
		s.Balance, s.CreditsAvailable = codexCredits(c.HasCredits, c.Unlimited, c.Balance, rl.SpendControlReached, rl.Primary != nil || rl.Secondary != nil)
	}
	return s, len(s.Windows) > 0 || s.Balance != nil
}

// ParseCodexAppRateLimits decodes the result of Codex app-server's account/rateLimits/read into a
// UsageNodeAccount, preserving expired windows so the hub can retire stale cross-machine readings.
func ParseCodexAppRateLimits(raw json.RawMessage, sourceKey string, labelFn func(accountID string) string, now time.Time) (proto.UsageNodeAccount, bool) {
	type window struct {
		UsedPercent        *float64 `json:"usedPercent"`
		WindowDurationMins *int     `json:"windowDurationMins"`
		ResetsAt           *int64   `json:"resetsAt"`
	}
	type credits struct {
		HasCredits bool            `json:"hasCredits"`
		Unlimited  bool            `json:"unlimited"`
		Balance    json.RawMessage `json:"balance"`
	}
	type limits struct {
		LimitID             string   `json:"limitId"`
		PlanType            string   `json:"planType"`
		Primary             *window  `json:"primary"`
		Secondary           *window  `json:"secondary"`
		Credits             *credits `json:"credits"`
		SpendControlReached *bool    `json:"spendControlReached"`
	}
	var result struct {
		AccountID           string             `json:"accountId"`
		RateLimits          *limits            `json:"rateLimits"`
		RateLimitsByLimitID map[string]*limits `json:"rateLimitsByLimitId"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil {
		return proto.UsageNodeAccount{}, false
	}
	bucket := result.RateLimitsByLimitID["codex"]
	if bucket == nil && result.RateLimits != nil && (result.RateLimits.LimitID == "codex" || result.RateLimits.LimitID == "") {
		bucket = result.RateLimits
	}
	if bucket == nil {
		return proto.UsageNodeAccount{}, false
	}
	windows := []proto.UsageWindow{}
	for _, w := range []*window{bucket.Primary, bucket.Secondary} {
		if w != nil {
			windows = appendCodexWindow(windows, w.UsedPercent, w.WindowDurationMins, w.ResetsAt)
		}
	}
	var balance *proto.UsageBalance
	var creditsAvailable bool
	if c := bucket.Credits; c != nil {
		balance, creditsAvailable = codexCredits(c.HasCredits, c.Unlimited, c.Balance, bucket.SpendControlReached, bucket.Primary != nil || bucket.Secondary != nil)
	}
	if len(windows) == 0 && balance == nil {
		return proto.UsageNodeAccount{}, false
	}
	sort.SliceStable(windows, func(i, j int) bool { return windows[i].WindowMinutes < windows[j].WindowMinutes })
	plan := strings.ToLower(strings.TrimSpace(bucket.PlanType))
	var label string
	if labelFn != nil {
		label = labelFn(result.AccountID)
	}
	account := proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider: "codex", Name: CodexAccountName(plan), Plan: plan,
			AccountLabel: label, Windows: windows, Balance: balance,
			CreditsAvailable: creditsAvailable, SampledAt: now.UTC(),
		},
		SourceKey: sourceKey,
	}
	switch plan {
	case "free", "go", "plus", "pro", "prolite", "promax":
		// Workspace members can share an account ID without sharing their individual limits.
		if id := strings.TrimSpace(result.AccountID); id != "" {
			account.AccountKey = HashKey(id)
		}
	}
	return account, true
}
