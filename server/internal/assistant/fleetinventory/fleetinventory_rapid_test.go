package fleetinventory

// Randomized rapid property tests for fleet inventory projections: unread
// quiet/auto-settle classification and list projection, background-unread
// evidence and projection, fold placement/rollups across machines, assistant
// protection and visibility helpers, and pending-card filing/title projection.
//
// Every expected value comes from an independent declarative oracle in this
// file. Deterministic witnesses reach every branch first; rapid.Check then
// explores bounded random inputs and hit counters fail closed if a branch was
// never exercised.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type rapidFIHits map[string]int

func (h rapidFIHits) hit(name string) { h[name]++ }

func (h rapidFIHits) require(tb rapidFITB, names ...string) {
	tb.Helper()
	for _, name := range names {
		if h[name] == 0 {
			tb.Fatalf("branch %q was never reached (hits=%v)", name, map[string]int(h))
		}
	}
}

type rapidFITB interface {
	Helper()
	Fatalf(string, ...any)
	Fatal(...any)
}

// rapidFIText is one catalog entry with its declared classification flags.
// The catalog keeps source pure ASCII (CJK fixtures use unicode escapes).
// The flags separate the per-field production rules:
//   - handoff applies to Title, LastText and Work.Line.
//   - question is endsWithQuestion(strings.TrimSpace(LastText)), used by
//     cleanQuietCandidate (decorated trailing questions count).
//   - bgQuestion is BackgroundUnread's raw trimmed suffix ?/\uff1f check, which does
//     not strip markdown decoration.
//   - refusal is refusalOrErrorText(text), applying to Title, LastText and Work.Line.
//   - titleRefusal is the extra Title-only hasRefusalOrError evidence from a
//     prefix remainder or a middle-dot decorated segment.
type rapidFIText struct {
	text         string
	handoff      bool
	question     bool
	bgQuestion   bool
	refusal      bool
	titleRefusal bool
}

var rapidFITextCatalog = []rapidFIText{
	{},
	{text: "All checks passed."},
	{text: "Build finished cleanly."},
	{text: "Completed all checks cleanly."},
	{text: "Done."},
	{text: "failed=0 errors=0 across suites."},
	{text: "Error-free build completed. 0 failures across 42 tests."},
	{text: "failed: 0 checks."},
	{text: "\u5931\u8d25: 0\uff0c\u5168\u90e8\u901a\u8fc7\u3002"}, // failure: 0, all passed
	{text: "Task title"},
	{text: "/cmd \u00b7 daily check"},
	{text: "@bot \u00b7 summarize diff"},
	{text: "/start"},
	{text: "Persona"},
	{text: "Should we proceed?", question: true, bgQuestion: true},
	{text: "**Should we proceed?**", question: true},
	{text: "Continue\uff1f", question: true, bgQuestion: true},
	{text: "**Continue\uff1f**", question: true},
	{text: "\u662f\u5426\u7ee7\u7eed\uff1f", question: true, bgQuestion: true}, // continue?
	{text: "Handoff: next steps", handoff: true},
	{text: "Handover ready", handoff: true},
	{text: "**Hand-off** ", handoff: true},
	{text: "HANDOFF - ", handoff: true},
	{text: "\u4ea4\u63a5\uff1a", handoff: true}, // handoff:
	{text: "\u8bf7\u63a5\u624b", handoff: true}, // please take over
	{text: "Unable to run tool: HTTP 403 Forbidden.", refusal: true},
	{text: "Error: permission denied when reading token.", refusal: true},
	{text: "failed=3 checks did not pass.", refusal: true},
	{text: "errors=2 during validation.", refusal: true},
	{text: "failed=0 errors=3 during validation.", refusal: true},
	{text: "Error 0x80070005 while mounting share.", refusal: true},
	{text: "Sorry, I couldn't complete the deployment.", refusal: true},
	{text: "I'm sorry, I can't complete this.", refusal: true},
	{text: "I can\u2019t access the repository.", refusal: true},                                            // curly apostrophe
	{text: "\u5f88\u62b1\u6b49\uff0c\u6211\u65e0\u6cd5\u8bbf\u95ee\u8be5\u4ed3\u5e93\u3002", refusal: true}, // sorry, cannot access
	{text: "\u8bbe\u5b9a\u5907\u4ef6\u3092\u5b9f\u884c\u3067\u304d\u307e\u305b\u3093\u3067\u3057\u305f\u3002", refusal: true},
	{text: "/cmd \u00b7 failed", titleRefusal: true},
	{text: "Error: build failed", refusal: true},
}

var rapidFITextByText = func() map[string]rapidFIText {
	m := make(map[string]rapidFIText, len(rapidFITextCatalog))
	for _, e := range rapidFITextCatalog {
		m[e.text] = e
	}
	return m
}()

func rapidFIFlags(text string) rapidFIText {
	if e, ok := rapidFITextByText[text]; ok {
		return e
	}
	return rapidFIText{text: text}
}

func rapidFITextIndex(text string) int {
	for i, e := range rapidFITextCatalog {
		if e.text == text {
			return i
		}
	}
	panic("rapid text catalog is missing " + text)
}

// rapidFICleanIndex lists catalog entries that are clean last-text/title values.
func rapidFICleanIndexes() []int {
	var out []int
	for i, e := range rapidFITextCatalog {
		if !e.handoff && !e.question && !e.refusal && !e.titleRefusal {
			out = append(out, i)
		}
	}
	return out
}

// TestRapidValidateUnreadQuietSettings covers origin, prefix and settle-hours
// validation bounds, deduplication and idempotency.
func TestRapidValidateUnreadQuietSettings(t *testing.T) {
	hits := rapidFIHits{}
	checkOrigins := func(tb rapidFITB, in []string) {
		tb.Helper()
		got, err := ValidateUnreadQuietOrigins(in)
		var want []string
		valid := true
		for _, raw := range in {
			v := strings.TrimSpace(raw)
			if !slices.Contains(QuietOriginAllowlist, v) {
				valid = false
				break
			}
			if !slices.Contains(want, v) {
				want = append(want, v)
			}
		}
		if !valid {
			if err == nil {
				tb.Fatalf("ValidateUnreadQuietOrigins(%v) accepted unsupported input", in)
			}
			hits.hit("origins_rejected")
			return
		}
		if err != nil || !slices.Equal(got, want) {
			tb.Fatalf("ValidateUnreadQuietOrigins(%v) = %v, %v; want %v", in, got, err, want)
		}
		if len(got) > 0 {
			hits.hit("origins_valid")
		} else {
			hits.hit("origins_empty")
		}
		again, err := ValidateUnreadQuietOrigins(got)
		if err != nil || !slices.Equal(again, got) {
			tb.Fatalf("ValidateUnreadQuietOrigins not idempotent: %v -> %v, %v", got, again, err)
		}
	}
	checkPrefixes := func(tb rapidFITB, in []string) {
		tb.Helper()
		got, err := ValidateUnreadQuietPrefixes(in)
		var want []string
		bad := false
		for _, raw := range in {
			v := strings.TrimSpace(raw)
			if v == "" || utf8.RuneCountInString(v) > MaxUnreadQuietPrefixRunes {
				bad = true
				break
			}
			control := false
			for _, r := range v {
				if unicode.IsControl(r) {
					control = true
					break
				}
			}
			if control {
				bad = true
				break
			}
			if !slices.Contains(want, v) {
				want = append(want, v)
			}
			if len(want) > MaxUnreadQuietPrefixes {
				bad = true
				break
			}
		}
		if bad {
			if err == nil {
				tb.Fatalf("ValidateUnreadQuietPrefixes(%v) accepted invalid input", in)
			}
			hits.hit("prefixes_rejected")
			return
		}
		if err != nil || !slices.Equal(got, want) {
			tb.Fatalf("ValidateUnreadQuietPrefixes(%v) = %v, %v; want %v", in, got, err, want)
		}
		if len(got) == 0 {
			hits.hit("prefixes_empty")
		} else {
			hits.hit("prefixes_valid")
		}
		again, err := ValidateUnreadQuietPrefixes(got)
		if err != nil || !slices.Equal(again, got) {
			tb.Fatalf("ValidateUnreadQuietPrefixes not idempotent: %v -> %v, %v", got, again, err)
		}
	}
	checkHours := func(tb rapidFITB, h int) {
		tb.Helper()
		got, err := ValidateUnreadSettleHours(h)
		if h < 0 || h > MaxUnreadSettleHours {
			if err == nil {
				tb.Fatalf("ValidateUnreadSettleHours(%d) accepted out-of-range value", h)
			}
			hits.hit("hours_rejected")
			return
		}
		if err != nil || got != h {
			tb.Fatalf("ValidateUnreadSettleHours(%d) = %d, %v; want %d", h, got, err, h)
		}
		hits.hit("hours_valid")
	}

	// Deterministic witnesses.
	checkOrigins(t, nil)
	checkOrigins(t, []string{" lark_agent ", "extension", "lark_agent", "channel"})
	checkOrigins(t, []string{"task"})
	checkOrigins(t, []string{""})
	checkPrefixes(t, nil)
	checkPrefixes(t, []string{" /cmd \u00b7 ", "@bot \u00b7", "/cmd \u00b7"})
	checkPrefixes(t, []string{"   "})
	checkPrefixes(t, []string{"bad\nline"})
	checkPrefixes(t, []string{"bad\u0085c1"})
	checkPrefixes(t, []string{strings.Repeat("a", MaxUnreadQuietPrefixRunes)})
	checkPrefixes(t, []string{strings.Repeat("a", MaxUnreadQuietPrefixRunes+1)})
	many := make([]string, MaxUnreadQuietPrefixes+1)
	for i := range many {
		many[i] = fmt.Sprintf("p%02d", i)
	}
	checkPrefixes(t, many)
	checkHours(t, 0)
	checkHours(t, 72)
	checkHours(t, MaxUnreadSettleHours)
	checkHours(t, -1)
	checkHours(t, MaxUnreadSettleHours+1)

	originPool := []string{"lark_agent", "extension", "channel", "task", " lark_agent ", "", "user", "unknown"}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "nOrigins")
		in := make([]string, 0, n)
		for i := range n {
			in = append(in, originPool[rapid.IntRange(0, len(originPool)-1).Draw(rt, fmt.Sprintf("origin%d", i))])
		}
		checkOrigins(rt, in)

		n = rapid.IntRange(0, 24).Draw(rt, "nPrefixes")
		prefixPool := []string{" /cmd \u00b7 ", "@bot \u00b7", "", "   ", "a\tb", "bad\nline", "bad\u0085c1", strings.Repeat("a", MaxUnreadQuietPrefixRunes), strings.Repeat("b", MaxUnreadQuietPrefixRunes+1)}
		in = make([]string, 0, n)
		for i := range n {
			if rapid.Bool().Draw(rt, fmt.Sprintf("unique%d", i)) {
				in = append(in, fmt.Sprintf("p%02d", i))
			} else {
				in = append(in, prefixPool[rapid.IntRange(0, len(prefixPool)-1).Draw(rt, fmt.Sprintf("prefix%d", i))])
			}
		}
		checkPrefixes(rt, in)

		checkHours(rt, rapid.IntRange(-3, MaxUnreadSettleHours+3).Draw(rt, "hours"))
	})
	hits.require(t, "origins_rejected", "origins_valid", "origins_empty", "prefixes_rejected", "prefixes_valid",
		"prefixes_empty", "hours_rejected", "hours_valid")
}

// ---- Unread quiet / background unread model ----

type rapidFIOwnerMsg struct {
	at    time.Time
	known bool
}

type rapidFIProt struct {
	protected bool
	known     bool
}

type rapidFIDelivery struct {
	match bool
	rev   int64
	at    time.Time
}

type rapidFICtx struct {
	now       time.Time
	policy    UnreadQuietPolicy
	ownerMsg  map[string]rapidFIOwnerMsg
	promoted  map[string]bool
	pinned    map[string]bool
	protected map[string]rapidFIProt
	delivered map[string]rapidFIDelivery
}

func (c rapidFICtx) context() UnreadQuietContext {
	q := NewUnreadQuietContext(c.now, c.policy,
		func(id string) (time.Time, bool) {
			e, ok := c.ownerMsg[id]
			if !ok {
				return time.Time{}, false
			}
			return e.at, e.known
		},
		func(id string, _, _ time.Time) bool { return c.promoted[id] },
		func(id string) bool { return c.pinned[id] },
		func(id string) (bool, bool) {
			p, ok := c.protected[id]
			if !ok {
				return false, true
			}
			return p.protected, p.known
		})
	return q.WithDelivery(func(id string, rev int64, at time.Time) bool {
		d, ok := c.delivered[id]
		return ok && d.match && d.rev == rev && d.at.Equal(at)
	})
}

func rapidFICtxNow(c rapidFICtx) time.Time { return c.now.Round(0) }

func rapidFIUnattended(c rapidFICtx, id string) bool {
	e, ok := c.ownerMsg[id]
	return ok && e.known && e.at.IsZero()
}

func rapidFIrecentOwner(c rapidFICtx, id string, cutoff time.Time) bool {
	e, ok := c.ownerMsg[id]
	if !ok || !e.known {
		return true
	}
	return !e.at.IsZero() && e.at.Round(0).After(cutoff)
}

func rapidFIIsPromoted(c rapidFICtx, s *proto.Session) bool { return c.promoted[s.SessionID] }

func rapidFIProtectedByCallback(c rapidFICtx, id string) (bool, bool) {
	p, ok := c.protected[id]
	if !ok {
		return false, true
	}
	return p.protected, p.known
}

func rapidFIMatchesPrefix(title string, prefixes []string) bool {
	if title == "" {
		return false
	}
	for _, raw := range prefixes {
		p := strings.TrimSpace(raw)
		if p != "" && strings.HasPrefix(title, p) {
			return true
		}
	}
	return false
}

func rapidFIIsProtectedAssistant(s *proto.Session, cb func(string) (bool, bool)) bool {
	if !s.Assistant {
		return s.Origin == "channel" && s.OpenedBy == ""
	}
	if strings.TrimSpace(s.Title) == "Persona" {
		return true
	}
	switch s.Origin {
	case "task", "lark_agent", "extension", "spawned":
	default:
		return true
	}
	if cb == nil {
		return true
	}
	protected, known := cb(s.SessionID)
	return !known || protected
}

func rapidFIIsCodexSubagent(s *proto.Session) bool {
	if s.Agent != "codex" && !strings.HasPrefix(s.SourceKind, "codex_") {
		return false
	}
	return s.IsSubagent || s.ParentSessionID != "" || s.ParentThreadID != "" ||
		(s.RootSessionID != "" && s.RootSessionID != s.SessionID)
}

func rapidFIIsAgentIntroduced(s *proto.Session) bool {
	agentIntroduced := s.Hierarchy != nil && s.Hierarchy.AgentIntroduced
	asking := ""
	origin := ""
	if s.Hierarchy != nil {
		asking = s.Hierarchy.AskingParentSessionID
		origin = s.Hierarchy.SubagentOrigin
	}
	return agentIntroduced || s.IsSubagent || rapidFIIsCodexSubagent(s) || s.ParentSessionID != "" ||
		asking != "" || origin != "" || (s.RootSessionID != "" && s.RootSessionID != s.SessionID)
}

func rapidFIBackgroundLaunch(s *proto.Session) bool {
	if s.ParentSessionID != "" || strings.TrimSpace(s.LastText) == "" {
		return false
	}
	agentIntroduced := s.Hierarchy != nil && s.Hierarchy.AgentIntroduced
	scheduledRun := s.Hierarchy != nil && s.Hierarchy.ScheduledRun
	runtimeDispatch := s.Hierarchy != nil && s.Hierarchy.RuntimeDispatch
	if !s.StartedByPersona {
		return s.SourceKind == proto.SourceRuntime && runtimeDispatch && !scheduledRun &&
			!rapidFIIsAgentIntroduced(s) && strings.TrimSpace(s.Title) != "" && s.Origin == "" &&
			s.CreationID() == "" && s.Todo == nil && s.CompletedTodo() == nil
	}
	score := 0
	if id := s.CreationID(); id != "" {
		todo := s.Todo
		if todo == nil {
			todo = s.CompletedTodo()
		}
		if todo == nil || todo.Cancelled || todo.ID != id {
			return false
		}
		score += 2
		if agentIntroduced {
			score++
		}
	}
	if s.SourceKind == proto.SourceRuntime && scheduledRun {
		score += 2
		if s.Todo == nil && s.CompletedTodo() == nil {
			score++
		}
	}
	if s.WokeByTask {
		score++
	}
	return score >= 3
}

func rapidFIBackgroundUnread(s *proto.Session) bool {
	if s.State != proto.StateUnread || s.Status != proto.StatusDone || s.SessionID == "" ||
		s.Assistant || s.Archived || s.IsDeleted() || s.Starting || s.AwaitingFirstMessage ||
		s.PendingInteractions != 0 || s.AwaitsReply || s.Asks != "" || s.AskingParentSessionID() != "" ||
		s.AttentionReason != "" || s.TurnError != "" || s.TurnErrorCode != "" || s.TurnErrorKind != "" ||
		s.StartError != "" || s.StartErrorCode != "" || s.FailureReason != "" || s.Undelivered != nil ||
		len(s.Queued) != 0 || s.BackgroundWorking || s.BackgroundWaiting || s.BypassPending {
		return false
	}
	if v := s.View(); v == nil || v.Phase != agentviewwire.AgentPhaseDone || v.Counted {
		return false
	}
	if w := s.Work; w != nil && (w.Phase != "" && w.Phase != proto.WorkDone || w.NeedsYou != 0 ||
		w.Failed != 0 || w.Running != 0 || w.On != "" || w.InteractionID != "" || len(w.Questions) != 0 || w.Deferred) {
		return false
	}
	if s.Work != nil && s.Work.Closeout != nil {
		c := s.Work.Closeout
		if c.Status != proto.CloseoutDone || c.Missing != "" || c.Waiting != "" || c.Unblock == proto.WaitUser {
			return false
		}
	}
	if c := s.Children(); c.NeedsYou != 0 || c.Working != 0 || c.SidesUnread != 0 {
		return false
	}
	title := strings.TrimSpace(s.Title)
	parentAgentID := ""
	runtimeFollowup := false
	if s.Hierarchy != nil {
		parentAgentID = s.Hierarchy.ParentAgentID
		runtimeFollowup = s.Hierarchy.RuntimeFollowup
	}
	if s.Origin != "" && s.Origin != "subagent" || s.OpenedBy != "" || len(s.Channels) != 0 ||
		s.TitleManual || s.TitleSource == proto.TitleSourceManual || parentAgentID != "" || s.ExternalTurn() ||
		runtimeFollowup || strings.HasPrefix(title, "/") || strings.HasPrefix(title, "@") {
		return false
	}
	scheduledRun := s.Hierarchy != nil && s.Hierarchy.ScheduledRun
	runtimeDispatch := s.Hierarchy != nil && s.Hierarchy.RuntimeDispatch
	if !rapidFIIsAgentIntroduced(s) && (s.Hierarchy == nil || !scheduledRun && !runtimeDispatch) && !s.WokeByTask {
		return false
	}
	titleFlags := rapidFIFlags(s.Title)
	lastFlags := rapidFIFlags(s.LastText)
	workFlags := rapidFIText{}
	if s.Work != nil {
		workFlags = rapidFIFlags(s.Work.Line)
	}
	if titleFlags.handoff || lastFlags.handoff || workFlags.handoff || lastFlags.bgQuestion {
		return false
	}
	origin := ""
	if s.Hierarchy != nil {
		origin = s.Hierarchy.SubagentOrigin
	}
	switch origin {
	case proto.SubagentOriginA2A, proto.SubagentOriginDispatch, proto.SubagentOriginSpawned,
		proto.SubagentOriginNative, proto.SubagentOriginRuntime:
		return s.ParentSessionID != "" && s.ParentSessionID != s.SessionID
	case "":
		if s.IsSubagent || rapidFIIsCodexSubagent(s) {
			return s.ParentSessionID != s.SessionID
		}
	default:
		return false
	}
	return rapidFIBackgroundLaunch(s)
}

// rapidFITitleRefusal restates hasRefusalOrError's title-specific evidence:
// refusalOrErrorText on the Title itself, on a configured prefix remainder, and
// on each middle-dot decorated segment. LastText and Work.Line use refusal
// flags directly and never gain this title-only evidence.
func rapidFITitleRefusal(s *proto.Session, quietPrefixes []string) bool {
	flags := rapidFIFlags(s.Title)
	if flags.refusal || flags.titleRefusal {
		return true
	}
	title := strings.TrimSpace(s.Title)
	for _, raw := range quietPrefixes {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(title, p); ok && rapidFIFlags(strings.TrimSpace(rest)).refusal {
			return true
		}
	}
	for rem := title; ; {
		_, after, ok := strings.Cut(rem, "\u00b7")
		if !ok {
			break
		}
		if rapidFIFlags(strings.TrimSpace(after)).refusal {
			return true
		}
		rem = after
	}
	return false
}

func rapidFICleanCandidate(s *proto.Session, quietPrefixes []string) bool {
	if s.State != proto.StateUnread || s.Status != proto.StatusDone || s.SessionID == "" ||
		s.Archived || s.IsDeleted() || s.Starting || s.AwaitingFirstMessage ||
		s.PendingInteractions != 0 || s.AwaitsReply || s.Asks != "" || s.AskingParentSessionID() != "" ||
		s.AttentionReason != "" || s.TurnError != "" || s.TurnErrorCode != "" || s.TurnErrorKind != "" ||
		s.StartError != "" || s.StartErrorCode != "" || s.FailureReason != "" || s.Undelivered != nil ||
		len(s.Queued) != 0 || s.BackgroundWorking || s.BackgroundWaiting || s.BypassPending {
		return false
	}
	if v := s.View(); v == nil || v.Phase != agentviewwire.AgentPhaseDone || v.Counted {
		return false
	}
	if w := s.Work; w != nil && (w.Phase != "" && w.Phase != proto.WorkDone || w.NeedsYou != 0 ||
		w.Failed != 0 || w.Running != 0 || w.On != "" || w.InteractionID != "" || len(w.Questions) != 0 || w.Deferred) {
		return false
	}
	if s.Work != nil && s.Work.Closeout != nil {
		c := s.Work.Closeout
		if c.Status != proto.CloseoutDone || c.Missing != "" || c.Waiting != "" || c.Unblock == proto.WaitUser {
			return false
		}
	}
	if s.Todo != nil && !s.Todo.Cancelled {
		return false
	}
	if ts := s.TopicSummary(); ts != nil && ts.NeedsAction > 0 {
		return false
	}
	if c := s.Children(); c.NeedsYou != 0 || c.Working != 0 || c.SidesUnread != 0 {
		return false
	}
	titleFlags := rapidFIFlags(s.Title)
	lastFlags := rapidFIFlags(s.LastText)
	workFlags := rapidFIText{}
	if s.Work != nil {
		workFlags = rapidFIFlags(s.Work.Line)
	}
	if titleFlags.handoff || lastFlags.handoff || workFlags.handoff || lastFlags.question {
		return false
	}
	return !rapidFITitleRefusal(s, quietPrefixes) && !lastFlags.refusal && !workFlags.refusal
}

func rapidFIClassify(c rapidFICtx, s *proto.Session) (bool, string) {
	if s == nil || !c.policy.Any() || rapidFIIsPromoted(c, s) || c.pinned[s.SessionID] ||
		rapidFIIsProtectedAssistant(s, func(id string) (bool, bool) { return rapidFIProtectedByCallback(c, id) }) {
		return false, ""
	}
	if !rapidFICleanCandidate(s, c.policy.QuietPrefixes) {
		return false, ""
	}
	if c.policy.HideBackgroundUnread && rapidFIBackgroundUnread(s) && rapidFIUnattended(c, s.SessionID) {
		return true, "background"
	}
	if c.policy.HideBackgroundUnread && !s.ExternalTurn() {
		if d, ok := c.delivered[s.SessionID]; ok && d.match && d.rev == s.Rev && d.at.Equal(s.UpdatedAt) && rapidFIUnattended(c, s.SessionID) {
			return true, "delivered"
		}
	}
	runtimeFollowup := s.Hierarchy != nil && s.Hierarchy.RuntimeFollowup
	noOwnerReply := !s.ExternalTurn() && !runtimeFollowup && rapidFIUnattended(c, s.SessionID)
	if c.policy.HideRoutineTaskUnread && s.Origin == "task" && noOwnerReply {
		return true, "routine_task"
	}
	if len(c.policy.QuietOrigins) > 0 && s.Origin != "" && slices.Contains(c.policy.QuietOrigins, s.Origin) && noOwnerReply {
		return true, "origin"
	}
	if len(c.policy.QuietPrefixes) > 0 && rapidFIMatchesPrefix(strings.TrimSpace(s.Title), c.policy.QuietPrefixes) && noOwnerReply {
		return true, "prefix"
	}
	if c.policy.SettleHours > 0 && !c.now.IsZero() && !s.UpdatedAt.IsZero() && !s.ExternalTurn() {
		cutoff := c.now.Add(-time.Duration(c.policy.SettleHours) * time.Hour)
		if !s.UpdatedAt.Round(0).After(cutoff) && !rapidFIrecentOwner(c, s.SessionID, cutoff) {
			return true, "settled"
		}
	}
	return false, ""
}

func rapidFIUnreadSettleDue(c rapidFICtx, list []proto.Session) time.Time {
	if c.policy.SettleHours <= 0 || c.now.IsZero() {
		return time.Time{}
	}
	window := time.Duration(c.policy.SettleHours) * time.Hour
	var earliest time.Time
	for i := range list {
		row := &list[i]
		bg := row.Hierarchy != nil && row.Hierarchy.BackgroundUnread == proto.BoolTrue
		if bg || row.UpdatedAt.IsZero() || row.ExternalTurn() || rapidFIIsPromoted(c, row) || c.pinned[row.SessionID] ||
			rapidFIIsProtectedAssistant(row, func(id string) (bool, bool) { return rapidFIProtectedByCallback(c, id) }) ||
			!rapidFICleanCandidate(row, c.policy.QuietPrefixes) {
			continue
		}
		anchor := row.UpdatedAt.Round(0)
		e, ok := c.ownerMsg[row.SessionID]
		if !ok || !e.known {
			continue
		}
		if at := e.at.Round(0); at.After(anchor) {
			anchor = at
		}
		due := anchor.Add(window)
		if due.After(c.now) && (earliest.IsZero() || due.Before(earliest)) {
			earliest = due
		}
	}
	return earliest
}

func rapidFICheckProjection(tb rapidFITB, c rapidFICtx, orig []proto.Session, hits rapidFIHits) []proto.Session {
	tb.Helper()
	anyRule := c.policy.Any()
	type expect struct {
		promoted bool
		quiet    bool
		next     proto.OptionalBool
		updated  bool
	}
	expects := make([]expect, len(orig))
	var wantFolded []string
	for i := range orig {
		row := &orig[i]
		promoted := row.State == proto.StateUnread && (anyRule || rapidFIIsAgentIntroduced(row)) && c.promoted[row.SessionID]
		quiet := false
		if anyRule && !promoted && row.State == proto.StateUnread {
			quiet, _ = rapidFIClassify(c, row)
		}
		next := proto.BoolUnset
		if row.State == proto.StateUnread {
			switch {
			case promoted:
				if rapidFIIsAgentIntroduced(row) {
					next = proto.BoolFalse
				}
			case quiet:
				next = proto.BoolTrue
			case anyRule && rapidFIIsAgentIntroduced(row):
				next = proto.BoolFalse
			}
		}
		h := row.Hierarchy
		hadHint := h != nil && (h.ScheduledRun || h.RuntimeDispatch || h.RuntimeFollowup || h.BackgroundUnread != proto.BoolUnset)
		updated := next != proto.BoolUnset || hadHint
		expects[i] = expect{promoted: promoted, quiet: quiet, next: next, updated: updated}
		if next == proto.BoolTrue {
			wantFolded = append(wantFolded, row.SessionID)
		}
	}
	list := append([]proto.Session(nil), orig...)
	folded := ProjectUnreadQuiet(list, c.context())
	if !slices.Equal(folded, wantFolded) {
		tb.Fatalf("ProjectUnreadQuiet folded = %v, want %v", folded, wantFolded)
	}
	for i := range list {
		row := &list[i]
		ex := expects[i]
		got := proto.BoolUnset
		if row.Hierarchy != nil {
			got = row.Hierarchy.BackgroundUnread
		}
		wantGot := proto.BoolUnset
		if ex.updated {
			wantGot = ex.next
		}
		if got != wantGot {
			tb.Fatalf("row %q BackgroundUnread = %v, want %v (state=%q promoted=%v quiet=%v anyRule=%v)",
				row.SessionID, got, wantGot, row.State, ex.promoted, ex.quiet, anyRule)
		}
		if row.BackgroundUnread() != (wantGot == proto.BoolTrue) {
			tb.Fatalf("row %q BackgroundUnread() = %v, want %v", row.SessionID, row.BackgroundUnread(), wantGot == proto.BoolTrue)
		}
		if row.Hierarchy != nil && ex.updated && (row.Hierarchy.ScheduledRun || row.Hierarchy.RuntimeDispatch || row.Hierarchy.RuntimeFollowup) {
			tb.Fatalf("row %q runtime hints were not cleared: %+v", row.SessionID, row.Hierarchy)
		}
		o := orig[i]
		if row.State != o.State || !row.SeenAt.Equal(o.SeenAt) || row.Archived != o.Archived || !row.UpdatedAt.Equal(o.UpdatedAt) {
			tb.Fatalf("projection mutated list-only fields of %q", row.SessionID)
		}
		if ex.next == proto.BoolTrue {
			hits.hit("project_folded")
		} else if ex.next == proto.BoolFalse {
			hits.hit("project_explicit_false")
		} else {
			hits.hit("project_unset")
		}
	}
	return list
}

func rapidFICheckBackgroundProjection(tb rapidFITB, c rapidFICtx, orig []proto.Session, enabled bool, hits rapidFIHits) {
	tb.Helper()
	unattended := func(id string) bool { return rapidFIUnattended(c, id) }
	type expect struct {
		bg     bool
		next   proto.OptionalBool
		update bool
	}
	expects := make([]expect, len(orig))
	for i := range orig {
		row := &orig[i]
		bg := enabled && rapidFIBackgroundUnread(row) && unattended(row.SessionID)
		next := proto.BoolUnset
		if row.State == proto.StateUnread {
			switch {
			case enabled && bg:
				next = proto.BoolTrue
			case enabled && rapidFIIsAgentIntroduced(row):
				next = proto.BoolFalse
			}
		}
		h := row.Hierarchy
		hadHint := h != nil && (h.ScheduledRun || h.RuntimeDispatch || h.RuntimeFollowup || h.BackgroundUnread != proto.BoolUnset)
		expects[i] = expect{bg: bg, next: next, update: next != proto.BoolUnset || hadHint}
	}
	list := append([]proto.Session(nil), orig...)
	ProjectBackgroundUnread(list, enabled, unattended)
	for i := range list {
		row := &list[i]
		ex := expects[i]
		wantGot := proto.BoolUnset
		if ex.update {
			wantGot = ex.next
		}
		got := proto.BoolUnset
		if row.Hierarchy != nil {
			got = row.Hierarchy.BackgroundUnread
		}
		if got != wantGot {
			tb.Fatalf("ProjectBackgroundUnread row %q = %v, want %v (enabled=%v bg=%v)", row.SessionID, got, wantGot, enabled, ex.bg)
		}
		if row.BackgroundUnread() != (wantGot == proto.BoolTrue) {
			tb.Fatalf("ProjectBackgroundUnread row %q BackgroundUnread() = %v, want %v", row.SessionID, row.BackgroundUnread(), wantGot == proto.BoolTrue)
		}
		if !enabled && row.BackgroundUnread() {
			tb.Fatalf("disabled ProjectBackgroundUnread folded %q", row.SessionID)
		}
		switch {
		case enabled && ex.bg:
			hits.hit("bgproj_folded")
		case enabled && ex.next == proto.BoolFalse:
			hits.hit("bgproj_false")
		case enabled:
			hits.hit("bgproj_unset")
		default:
			hits.hit("bgproj_disabled")
		}
	}
}

// rapidFIQuietSpec describes one generated session for unread/background rules.
type rapidFIQuietSpec struct {
	id                    string
	state, status         string
	assistant             bool
	origin, openedBy      string
	titleIdx, lastIdx     int
	workLineIdx           int // -1 no work
	rev                   int64
	updatedAt, seenAt     time.Time
	externalTurn          bool
	runtimeFollowup       bool
	scheduledRun          bool
	runtimeDispatch       bool
	agentIntroduced       bool
	deleted               bool
	hiddenByDirectory     bool
	backgroundUnread      proto.OptionalBool
	viewPhase             string // "", done, working
	viewCounted           bool
	pendingInteractions   int
	awaitsReply           bool
	asks                  string
	attentionReason       string
	turnError             string
	turnErrorCode         string
	turnErrorKind         string
	startError            string
	startErrorCode        string
	failureReason         string
	undelivered           bool
	queued                int
	backgroundWorking     bool
	backgroundWaiting     bool
	bypassPending         bool
	starting              bool
	awaitingFirstMessage  bool
	archived              bool
	workNeedsYou          int
	workFailed            int
	workRunning           int
	workOn                string
	workInteraction       string
	workQuestions         int
	workDeferred          bool
	closeoutStatus        proto.CloseoutStatus
	closeoutMissing       string
	closeoutWaiting       string
	closeoutUnblock       string
	hasCloseout           bool
	todoID                string
	todoCancelled         bool
	topicNeedsAction      int
	childrenNeedsYou      int
	childrenWorking       int
	childrenSidesUnread   int
	startedByPersona      bool
	wokeByTask            bool
	sourceKind            string
	creationID            string
	completedTodoID       string
	agent                 string
	parentSessionID       string
	parentThreadID        string
	rootSessionID         string
	askingParentSessionID string
	parentAgentID         string
	isSubagent            bool
	subagentOrigin        string
	titleManual           bool
	titleSource           proto.TitleSource
	channels              []string
}

func (sp rapidFIQuietSpec) session() proto.Session {
	s := proto.Session{
		SessionID: sp.id, MachineID: "pc", State: sp.state, Status: sp.status, Assistant: sp.assistant,
		Origin: sp.origin, OpenedBy: sp.openedBy,
		Title: rapidFITextCatalog[sp.titleIdx].text, LastText: rapidFITextCatalog[sp.lastIdx].text,
		Rev: sp.rev, UpdatedAt: sp.updatedAt, SeenAt: sp.seenAt,
		PendingInteractions: sp.pendingInteractions, AwaitsReply: sp.awaitsReply, Asks: sp.asks,
		AttentionReason: sp.attentionReason, TurnError: sp.turnError, TurnErrorCode: sp.turnErrorCode,
		TurnErrorKind: sp.turnErrorKind, StartError: sp.startError, StartErrorCode: sp.startErrorCode,
		FailureReason: sp.failureReason, BackgroundWorking: sp.backgroundWorking,
		BackgroundWaiting: sp.backgroundWaiting, BypassPending: sp.bypassPending, Starting: sp.starting,
		AwaitingFirstMessage: sp.awaitingFirstMessage, Archived: sp.archived,
		StartedByPersona: sp.startedByPersona, WokeByTask: sp.wokeByTask, SourceKind: sp.sourceKind,
		Agent: sp.agent, IsSubagent: sp.isSubagent, ParentSessionID: sp.parentSessionID,
		ParentThreadID: sp.parentThreadID, RootSessionID: sp.rootSessionID,
		TitleManual: sp.titleManual, TitleSource: sp.titleSource, Channels: sp.channels,
	}
	if sp.undelivered {
		u := []proto.UndeliveredMessage{{Text: "retry"}}
		s.Undelivered = &u
	}
	if sp.queued > 0 {
		s.Queued = make([]string, sp.queued)
		for i := range s.Queued {
			s.Queued[i] = "continue"
		}
	}
	if sp.workLineIdx >= 0 || sp.workNeedsYou != 0 || sp.workFailed != 0 || sp.workRunning != 0 ||
		sp.workOn != "" || sp.workInteraction != "" || sp.workQuestions != 0 || sp.workDeferred || sp.hasCloseout {
		w := &proto.WorkState{
			Phase: proto.WorkDone, NeedsYou: sp.workNeedsYou, Failed: sp.workFailed, Running: sp.workRunning,
			On: sp.workOn, InteractionID: wireids.InteractionID(sp.workInteraction), Deferred: sp.workDeferred,
		}
		if sp.workLineIdx >= 0 {
			w.Line = rapidFITextCatalog[sp.workLineIdx].text
		}
		for range sp.workQuestions {
			w.Questions = append(w.Questions, proto.Question{})
		}
		if sp.hasCloseout {
			w.Closeout = &proto.Closeout{Status: sp.closeoutStatus, Missing: sp.closeoutMissing, Waiting: sp.closeoutWaiting, Unblock: sp.closeoutUnblock}
		}
		s.Work = w
	}
	if sp.todoID != "" {
		s.Todo = &proto.TodoRef{ID: sp.todoID, Cancelled: sp.todoCancelled}
	}
	needHierarchy := sp.externalTurn || sp.runtimeFollowup || sp.scheduledRun || sp.runtimeDispatch ||
		sp.agentIntroduced || sp.deleted || sp.hiddenByDirectory || sp.backgroundUnread != proto.BoolUnset ||
		sp.viewPhase != "" || sp.topicNeedsAction != 0 || sp.childrenNeedsYou != 0 || sp.childrenWorking != 0 ||
		sp.childrenSidesUnread != 0 || sp.askingParentSessionID != "" || sp.parentAgentID != "" || sp.subagentOrigin != ""
	if needHierarchy {
		h := &proto.SessionHierarchy{
			ScheduledRun: sp.scheduledRun, RuntimeDispatch: sp.runtimeDispatch, RuntimeFollowup: sp.runtimeFollowup,
			AgentIntroduced: sp.agentIntroduced, Deleted: sp.deleted, HiddenByDirectory: sp.hiddenByDirectory,
			BackgroundUnread: sp.backgroundUnread, ExternalTurn: sp.externalTurn,
			AskingParentSessionID: sp.askingParentSessionID, ParentAgentID: sp.parentAgentID,
			SubagentOrigin: sp.subagentOrigin,
		}
		switch sp.viewPhase {
		case "done":
			h.View = &agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseDone, Counted: sp.viewCounted}
		case "working":
			h.View = &agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseWorking}
		}
		if sp.topicNeedsAction != 0 {
			h.TopicSummary = &proto.ConversationTopicSummary{NeedsAction: sp.topicNeedsAction}
		}
		if sp.childrenNeedsYou != 0 || sp.childrenWorking != 0 || sp.childrenSidesUnread != 0 {
			h.Children = &proto.SessionChildren{NeedsYou: sp.childrenNeedsYou, Working: sp.childrenWorking, SidesUnread: sp.childrenSidesUnread}
		}
		s.Hierarchy = h
	}
	if sp.creationID != "" {
		s.SetCreationID(sp.creationID)
	}
	if sp.completedTodoID != "" {
		s.SetCompletedTodo(&proto.TodoRef{ID: sp.completedTodoID})
	}
	return s
}

// rapidFIVetoKinds applies one clean-candidate veto at a time.
func rapidFIVetoKinds() []func(*rapidFIQuietSpec) {
	return []func(*rapidFIQuietSpec){
		func(s *rapidFIQuietSpec) { s.state = proto.StateIdle },
		func(s *rapidFIQuietSpec) { s.status = proto.StatusWorking },
		func(s *rapidFIQuietSpec) { s.id = "" },
		func(s *rapidFIQuietSpec) { s.archived = true },
		func(s *rapidFIQuietSpec) { s.deleted = true },
		func(s *rapidFIQuietSpec) { s.starting = true },
		func(s *rapidFIQuietSpec) { s.awaitingFirstMessage = true },
		func(s *rapidFIQuietSpec) { s.pendingInteractions = 1 },
		func(s *rapidFIQuietSpec) { s.awaitsReply = true },
		func(s *rapidFIQuietSpec) { s.asks = "Proceed?" },
		func(s *rapidFIQuietSpec) { s.askingParentSessionID = "parent" },
		func(s *rapidFIQuietSpec) { s.attentionReason = "held" },
		func(s *rapidFIQuietSpec) { s.turnError = "timeout" },
		func(s *rapidFIQuietSpec) { s.turnErrorCode = "unavailable" },
		func(s *rapidFIQuietSpec) { s.turnErrorKind = "transient" },
		func(s *rapidFIQuietSpec) { s.startError = "failed" },
		func(s *rapidFIQuietSpec) { s.startErrorCode = "x" },
		func(s *rapidFIQuietSpec) { s.failureReason = "crashed" },
		func(s *rapidFIQuietSpec) { s.undelivered = true },
		func(s *rapidFIQuietSpec) { s.queued = 1 },
		func(s *rapidFIQuietSpec) { s.backgroundWorking = true },
		func(s *rapidFIQuietSpec) { s.backgroundWaiting = true },
		func(s *rapidFIQuietSpec) { s.bypassPending = true },
		func(s *rapidFIQuietSpec) { s.viewPhase = "" },
		func(s *rapidFIQuietSpec) { s.viewPhase = "working" },
		func(s *rapidFIQuietSpec) { s.viewCounted = true },
		func(s *rapidFIQuietSpec) { s.workNeedsYou = 1 },
		func(s *rapidFIQuietSpec) { s.workFailed = 1 },
		func(s *rapidFIQuietSpec) { s.workRunning = 1 },
		func(s *rapidFIQuietSpec) { s.workOn = "user" },
		func(s *rapidFIQuietSpec) { s.workInteraction = "ix" },
		func(s *rapidFIQuietSpec) { s.workQuestions = 1 },
		func(s *rapidFIQuietSpec) { s.workDeferred = true },
		func(s *rapidFIQuietSpec) { s.hasCloseout = true; s.closeoutStatus = proto.CloseoutBlocked },
		func(s *rapidFIQuietSpec) {
			s.hasCloseout = true
			s.closeoutStatus = proto.CloseoutDone
			s.closeoutMissing = "x"
		},
		func(s *rapidFIQuietSpec) {
			s.hasCloseout = true
			s.closeoutStatus = proto.CloseoutDone
			s.closeoutWaiting = "x"
		},
		func(s *rapidFIQuietSpec) {
			s.hasCloseout = true
			s.closeoutStatus = proto.CloseoutDone
			s.closeoutUnblock = proto.WaitUser
		},
		func(s *rapidFIQuietSpec) { s.todoID = "todo_1" },
		func(s *rapidFIQuietSpec) { s.topicNeedsAction = 1 },
		func(s *rapidFIQuietSpec) { s.childrenNeedsYou = 1 },
		func(s *rapidFIQuietSpec) { s.childrenWorking = 1 },
		func(s *rapidFIQuietSpec) { s.childrenSidesUnread = 1 },
	}
}

func rapidFIDrawQuietSpec(rt *rapid.T, name string, base time.Time, cleanIdx []int) rapidFIQuietSpec {
	sp := rapidFIQuietSpec{
		id:    fmt.Sprintf("%s-%d", name, rapid.IntRange(0, 3).Draw(rt, name+"Id")),
		state: proto.StateUnread, status: proto.StatusDone,
		titleIdx:    cleanIdx[rapid.IntRange(0, len(cleanIdx)-1).Draw(rt, name+"Title")],
		lastIdx:     cleanIdx[rapid.IntRange(0, len(cleanIdx)-1).Draw(rt, name+"Last")],
		workLineIdx: -1,
		rev:         int64(rapid.IntRange(1, 4).Draw(rt, name+"Rev")),
		updatedAt:   base.Add(time.Duration(rapid.IntRange(-100, 100).Draw(rt, name+"UpdatedMin")) * time.Hour),
		viewPhase:   "done",
	}
	// Rule-relevant fields.
	sp.origin = []string{"", "", "task", "lark_agent", "extension", "channel", "spawned", "user"}[rapid.IntRange(0, 7).Draw(rt, name+"Origin")]
	sp.assistant = rapid.Bool().Draw(rt, name+"Assistant")
	if rapid.Bool().Draw(rt, name+"OpenedBy") {
		sp.openedBy = "ext"
	}
	if rapid.Bool().Draw(rt, name+"TitleCatalog") {
		sp.titleIdx = rapid.IntRange(0, len(rapidFITextCatalog)-1).Draw(rt, name+"TitlePick")
	}
	if rapid.Bool().Draw(rt, name+"LastCatalog") {
		sp.lastIdx = rapid.IntRange(0, len(rapidFITextCatalog)-1).Draw(rt, name+"LastPick")
	}
	if rapid.Bool().Draw(rt, name+"WorkLine") {
		sp.workLineIdx = rapid.IntRange(0, len(rapidFITextCatalog)-1).Draw(rt, name+"WorkPick")
	}
	sp.externalTurn = rapid.Bool().Draw(rt, name+"ExternalTurn")
	sp.runtimeFollowup = rapid.Bool().Draw(rt, name+"RuntimeFollowup")
	sp.scheduledRun = rapid.Bool().Draw(rt, name+"ScheduledRun")
	sp.runtimeDispatch = rapid.Bool().Draw(rt, name+"RuntimeDispatch")
	sp.agentIntroduced = rapid.Bool().Draw(rt, name+"AgentIntroduced")
	sp.startedByPersona = rapid.Bool().Draw(rt, name+"StartedByPersona")
	sp.wokeByTask = rapid.Bool().Draw(rt, name+"WokeByTask")
	sp.sourceKind = []string{"", proto.SourceRuntime, "codex_cli"}[rapid.IntRange(0, 2).Draw(rt, name+"SourceKind")]
	sp.agent = []string{"", "claude", "codex"}[rapid.IntRange(0, 2).Draw(rt, name+"Agent")]
	if rapid.Bool().Draw(rt, name+"CreationID") {
		sp.creationID = []string{"todo_1", "todo_other"}[rapid.IntRange(0, 1).Draw(rt, name+"CreationIDVal")]
	}
	switch rapid.IntRange(0, 3).Draw(rt, name+"Todo") {
	case 0:
	case 1:
		sp.todoID = "todo_1"
	case 2:
		sp.todoID = "todo_other"
	case 3:
		sp.todoID = "todo_1"
		sp.todoCancelled = true
	}
	if rapid.Bool().Draw(rt, name+"CompletedTodo") {
		sp.completedTodoID = "todo_1"
	}
	if rapid.Bool().Draw(rt, name+"ParentSession") {
		sp.parentSessionID = "parent"
	}
	if rapid.Bool().Draw(rt, name+"ParentThread") {
		sp.parentThreadID = "pt"
	}
	if rapid.Bool().Draw(rt, name+"Root") {
		sp.rootSessionID = "root"
	}
	if rapid.Bool().Draw(rt, name+"IsSubagent") {
		sp.isSubagent = true
	}
	if rapid.Bool().Draw(rt, name+"SubagentOrigin") {
		sp.subagentOrigin = []string{proto.SubagentOriginA2A, proto.SubagentOriginDispatch, proto.SubagentOriginSpawned, proto.SubagentOriginNative, proto.SubagentOriginRuntime, "other"}[rapid.IntRange(0, 5).Draw(rt, name+"SubagentOriginVal")]
	}
	if rapid.Bool().Draw(rt, name+"ParentAgentID") {
		sp.parentAgentID = "agent"
	}
	if rapid.Bool().Draw(rt, name+"Channels") {
		sp.channels = []string{"chat"}
	}
	sp.titleManual = rapid.Bool().Draw(rt, name+"TitleManual")
	sp.titleSource = []proto.TitleSource{proto.TitleSourceUnknown, proto.TitleSourceManual, proto.TitleSourceAuto}[rapid.IntRange(0, 2).Draw(rt, name+"TitleSource")]
	if rapid.Bool().Draw(rt, name+"SeenAt") {
		sp.seenAt = base.Add(-time.Hour)
	}
	// Optional clean-candidate vetoes.
	nVeto := rapid.IntRange(0, 2).Draw(rt, name+"nVeto")
	vetoes := rapidFIVetoKinds()
	for i := range nVeto {
		vetoes[rapid.IntRange(0, len(vetoes)-1).Draw(rt, fmt.Sprintf("%sVeto%d", name, i))](&sp)
	}
	return sp
}

// rapidFIDrawCtx builds a random quiet context for the given session ids.
func rapidFIDrawCtx(rt *rapid.T, name string, base time.Time, ids []string) rapidFICtx {
	c := rapidFICtx{
		now:       base,
		ownerMsg:  map[string]rapidFIOwnerMsg{},
		promoted:  map[string]bool{},
		pinned:    map[string]bool{},
		protected: map[string]rapidFIProt{},
		delivered: map[string]rapidFIDelivery{},
	}
	if rapid.Bool().Draw(rt, name+"ZeroNow") {
		c.now = time.Time{}
	}
	c.policy.HideBackgroundUnread = rapid.Bool().Draw(rt, name+"HideBG")
	c.policy.HideRoutineTaskUnread = rapid.Bool().Draw(rt, name+"HideRoutine")
	origins := []string{"lark_agent", "extension", "channel"}
	if rapid.Bool().Draw(rt, name+"QuietOrigins") {
		for _, o := range origins {
			if rapid.Bool().Draw(rt, name+"Origin"+o) {
				c.policy.QuietOrigins = append(c.policy.QuietOrigins, o)
			}
		}
	}
	prefixes := []string{"/cmd \u00b7", "@bot \u00b7"}
	if rapid.Bool().Draw(rt, name+"QuietPrefixes") {
		for _, p := range prefixes {
			if rapid.Bool().Draw(rt, name+"Prefix"+p) {
				c.policy.QuietPrefixes = append(c.policy.QuietPrefixes, p)
			}
		}
	}
	c.policy.SettleHours = []int{0, 0, 1, 24, 72, MaxUnreadSettleHours}[rapid.IntRange(0, 5).Draw(rt, name+"SettleHours")]
	for _, id := range ids {
		if id == "" {
			continue
		}
		switch rapid.IntRange(0, 4).Draw(rt, name+"Owner"+id) {
		case 0:
			// absent: known=false
		case 1:
			c.ownerMsg[id] = rapidFIOwnerMsg{known: false}
		case 2:
			c.ownerMsg[id] = rapidFIOwnerMsg{known: true}
		case 3:
			c.ownerMsg[id] = rapidFIOwnerMsg{at: base.Add(-100 * time.Hour), known: true}
		case 4:
			c.ownerMsg[id] = rapidFIOwnerMsg{at: base.Add(-12 * time.Hour), known: true}
		}
		if rapid.Bool().Draw(rt, name+"Promoted"+id) {
			c.promoted[id] = true
		}
		if rapid.Bool().Draw(rt, name+"Pinned"+id) {
			c.pinned[id] = true
		}
		if rapid.Bool().Draw(rt, name+"Protected"+id) {
			c.protected[id] = rapidFIProt{protected: rapid.Bool().Draw(rt, name+"ProtectedVal"+id), known: rapid.Bool().Draw(rt, name+"ProtectedKnown"+id)}
		}
		if rapid.Bool().Draw(rt, name+"Delivered"+id) {
			c.delivered[id] = rapidFIDelivery{match: rapid.Bool().Draw(rt, name+"DeliveredVal"+id), rev: int64(rapid.IntRange(0, 4).Draw(rt, name+"DeliveredRev"+id)), at: base}
		}
	}
	return c
}

// TestRapidUnreadQuietProjectionAndBackground covers ClassifyUnreadQuiet,
// ShouldQuietUnread, ProjectUnreadQuiet, ProjectBackgroundUnread,
// BackgroundUnread and UnreadSettleDue against independent oracles.
func TestRapidUnreadQuietProjectionAndBackground(t *testing.T) {
	hits := rapidFIHits{}
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cleanIdx := rapidFICleanIndexes()

	checkSession := func(tb rapidFITB, c rapidFICtx, list []proto.Session) {
		tb.Helper()
		for i := range list {
			row := &list[i]
			fold, reason := rapidFIClassify(c, row)
			gotFold, gotReason := ClassifyUnreadQuiet(row, c.context())
			if gotFold != fold || gotReason != reason {
				tb.Fatalf("ClassifyUnreadQuiet(%q) = (%v, %q), want (%v, %q) [policy=%+v now=%v]", row.SessionID, gotFold, gotReason, fold, reason, c.policy, c.now)
			}
			if gotFold != ShouldQuietUnread(row, c.context()) {
				tb.Fatalf("ShouldQuietUnread(%q) = %v, want %v", row.SessionID, !gotFold, gotFold)
			}
			if gotFold {
				switch reason {
				case "background":
					hits.hit("reason_background")
				case "delivered":
					hits.hit("reason_delivered")
				case "routine_task":
					hits.hit("reason_routine_task")
				case "origin":
					hits.hit("reason_origin")
				case "prefix":
					hits.hit("reason_prefix")
				case "settled":
					hits.hit("reason_settled")
				default:
					tb.Fatalf("unknown reason %q", reason)
				}
				if c.promoted[row.SessionID] || c.pinned[row.SessionID] || !rapidFICleanCandidate(row, c.policy.QuietPrefixes) {
					tb.Fatalf("folded row %q violates a fail-open veto", row.SessionID)
				}
			} else {
				hits.hit("classify_not_folded")
			}
			if id := row.CreationID(); id != "" {
				switch {
				case !row.StartedByPersona:
					hits.hit("bg_creation_external")
				case row.Todo != nil && row.Todo.Cancelled:
					hits.hit("bg_creation_todo_cancelled")
				case row.Todo != nil && row.Todo.ID == id:
					hits.hit("bg_creation_todo_match")
				case row.Todo == nil && row.CompletedTodo() != nil && row.CompletedTodo().ID == id && !row.CompletedTodo().Cancelled:
					hits.hit("bg_creation_completed_match")
				case row.Todo == nil && row.CompletedTodo() == nil:
					hits.hit("bg_creation_missing_todo")
				default:
					hits.hit("bg_creation_todo_mismatch")
				}
			}
			if rapidFIBackgroundUnread(row) != BackgroundUnread(row) {
				tb.Fatalf("BackgroundUnread(%q) = %v, want %v", row.SessionID, BackgroundUnread(row), rapidFIBackgroundUnread(row))
			}
			if rapidFIBackgroundUnread(row) {
				hits.hit("background_unread_true")
			}
		}
		// Projection of the list and settle-due boundary.
		projected := rapidFICheckProjection(tb, c, list, hits)
		gotDue := UnreadSettleDue(projected, c.context())
		wantDue := rapidFIUnreadSettleDue(c, projected)
		if !gotDue.Equal(wantDue) {
			tb.Fatalf("UnreadSettleDue = %v, want %v", gotDue, wantDue)
		}
		if gotDue.IsZero() {
			hits.hit("due_zero")
		} else {
			hits.hit("due_future")
			if !gotDue.After(rapidFICtxNow(c)) {
				tb.Fatalf("UnreadSettleDue %v is not after now %v", gotDue, rapidFICtxNow(c))
			}
			if strings.Contains(gotDue.String(), "m=") {
				tb.Fatalf("UnreadSettleDue retained a monotonic reading: %v", gotDue)
			}
			// Boundary: at the due time the row settles (or an earlier rule folds it).
			cAt := c
			cAt.now = gotDue
			anyFold := false
			for i := range projected {
				row := projected[i]
				if fold, _ := rapidFIClassify(cAt, &row); fold {
					anyFold = true
					break
				}
			}
			if !anyFold {
				tb.Fatalf("UnreadSettleDue = %v but no visible unread row folds at that time (policy=%+v)", gotDue, c.policy)
			}
			hits.hit("due_boundary_settles")
		}
		// Background-unread projection (enabled and disabled).
		rapidFICheckBackgroundProjection(tb, c, list, true, hits)
		rapidFICheckBackgroundProjection(tb, c, list, false, hits)
	}

	// Deterministic witnesses for each reason and each veto class.
	cleanSpec := func(id string) rapidFIQuietSpec {
		return rapidFIQuietSpec{id: id, state: proto.StateUnread, status: proto.StatusDone, titleIdx: 1, lastIdx: 1, workLineIdx: -1, rev: 1, updatedAt: base.Add(-100 * time.Hour), viewPhase: "done"}
	}
	{
		// background rule
		sp := cleanSpec("bg")
		sp.sourceKind, sp.startedByPersona = proto.SourceRuntime, true
		sp.scheduledRun = true
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideBackgroundUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{"bg": {known: true}}}
		checkSession(t, c, []proto.Session{sp.session()})
	}
	{
		// delivered rule
		sp := cleanSpec("del")
		sp.runtimeFollowup = true
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideBackgroundUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{"del": {known: true}},
			delivered: map[string]rapidFIDelivery{"del": {match: true, rev: 1, at: sp.updatedAt}}}
		checkSession(t, c, []proto.Session{sp.session()})
	}
	{
		// routine task, origin, prefix
		sp := cleanSpec("task")
		sp.origin = "task"
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{"task": {known: true}}}
		checkSession(t, c, []proto.Session{sp.session()})
		sp2 := cleanSpec("lark")
		sp2.origin = "lark_agent"
		c2 := rapidFICtx{now: base, policy: UnreadQuietPolicy{QuietOrigins: []string{"lark_agent"}}, ownerMsg: map[string]rapidFIOwnerMsg{"lark": {known: true}}}
		checkSession(t, c2, []proto.Session{sp2.session()})
		sp3 := cleanSpec("pref")
		sp3.titleIdx = 10
		c3 := rapidFICtx{now: base, policy: UnreadQuietPolicy{QuietPrefixes: []string{"/cmd \u00b7"}}, ownerMsg: map[string]rapidFIOwnerMsg{"pref": {known: true}}}
		checkSession(t, c3, []proto.Session{sp3.session()})
	}
	{
		// settled rule and due boundary
		sp := cleanSpec("old")
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{SettleHours: 72}, ownerMsg: map[string]rapidFIOwnerMsg{"old": {at: base.Add(-100 * time.Hour), known: true}}}
		checkSession(t, c, []proto.Session{sp.session()})
		fresh := cleanSpec("due")
		fresh.updatedAt = base.Add(-10 * time.Hour)
		cDue := rapidFICtx{now: base, policy: UnreadQuietPolicy{SettleHours: 72}, ownerMsg: map[string]rapidFIOwnerMsg{"due": {at: base.Add(-100 * time.Hour), known: true}}}
		checkSession(t, cDue, []proto.Session{fresh.session()})
	}
	{
		// every clean-candidate veto keeps the row visible.
		for i, veto := range rapidFIVetoKinds() {
			sp := cleanSpec(fmt.Sprintf("veto%d", i))
			sp.origin = "task"
			veto(&sp)
			c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true, HideBackgroundUnread: true, QuietOrigins: []string{"task"}}, ownerMsg: map[string]rapidFIOwnerMsg{sp.id: {known: true}}}
			if sp.id == "" {
				c.ownerMsg = map[string]rapidFIOwnerMsg{}
			}
			checkSession(t, c, []proto.Session{sp.session()})
		}
		hits.hit("veto_witnesses")
	}
	{
		// protected / promoted / pinned fail-open.
		sp := cleanSpec("prot")
		sp.origin = "task"
		sp.assistant = true
		sp.titleIdx = 13 // Persona
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{"prot": {known: true}}}
		checkSession(t, c, []proto.Session{sp.session()})
		sp2 := cleanSpec("guest")
		sp2.origin = "channel"
		c2 := rapidFICtx{now: base, policy: UnreadQuietPolicy{QuietOrigins: []string{"channel"}}, ownerMsg: map[string]rapidFIOwnerMsg{"guest": {known: true}}}
		checkSession(t, c2, []proto.Session{sp2.session()})
		sp3 := cleanSpec("prom")
		sp3.origin = "task"
		c3 := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{"prom": {known: true}}, promoted: map[string]bool{"prom": true}}
		checkSession(t, c3, []proto.Session{sp3.session()})
		sp4 := cleanSpec("pin")
		sp4.origin = "task"
		c4 := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{"pin": {known: true}}, pinned: map[string]bool{"pin": true}}
		checkSession(t, c4, []proto.Session{sp4.session()})
	}
	{
		// Decorated trailing question: cleanQuietCandidate strips trailing markdown
		// wrappers and treats it as a question, while BackgroundUnread checks the raw
		// trimmed suffix and does not see a question on the decorated form.
		sp := cleanSpec("decoq")
		sp.lastIdx = rapidFITextIndex("**Should we proceed?**")
		sp.sourceKind, sp.startedByPersona, sp.scheduledRun = proto.SourceRuntime, true, true
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideBackgroundUnread: true, HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{sp.id: {known: true}}}
		row := sp.session()
		if folded, why := ClassifyUnreadQuiet(&row, c.context()); folded {
			t.Fatalf("decorated question folded=%v reason=%q, want visible", folded, why)
		}
		if !BackgroundUnread(&row) {
			t.Fatal("BackgroundUnread treated a decorated trailing question as a question")
		}
		checkSession(t, c, []proto.Session{row})

		plain := cleanSpec("plainq")
		plain.lastIdx = rapidFITextIndex("Should we proceed?")
		plain.sourceKind, plain.startedByPersona, plain.scheduledRun = proto.SourceRuntime, true, true
		cPlain := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideBackgroundUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{plain.id: {known: true}}}
		plainRow := plain.session()
		if BackgroundUnread(&plainRow) {
			t.Fatal("BackgroundUnread did not treat a plain trailing question as a question")
		}
		checkSession(t, cPlain, []proto.Session{plainRow})
	}
	{
		// Refusal parsing is field-specific: Title applies hasRefusalOrError
		// (prefix remainder and middle-dot decorated segments), while LastText and
		// Work.Line use refusalOrErrorText only.
		titleRefusal := cleanSpec("titleref")
		titleRefusal.titleIdx = rapidFITextIndex("/cmd \u00b7 failed")
		titleRefusal.origin = "task"
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{titleRefusal.id: {known: true}}}
		titleRow := titleRefusal.session()
		if folded, why := ClassifyUnreadQuiet(&titleRow, c.context()); folded {
			t.Fatalf("Title decorated refusal folded=%v reason=%q, want visible", folded, why)
		}
		checkSession(t, c, []proto.Session{titleRow})

		lastRefusal := cleanSpec("lastref")
		lastRefusal.lastIdx = rapidFITextIndex("/cmd \u00b7 failed")
		lastRefusal.origin = "task"
		cLast := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideRoutineTaskUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{lastRefusal.id: {known: true}}}
		lastRow := lastRefusal.session()
		if folded, why := ClassifyUnreadQuiet(&lastRow, cLast.context()); !folded || why != "routine_task" {
			t.Fatalf("LastText decorated refusal folded=%v reason=%q, want routine_task", folded, why)
		}
		checkSession(t, cLast, []proto.Session{lastRow})
	}
	{
		// CreationID evidence in backgroundLaunch: a matching active or completed
		// todo qualifies, while cancelled, mismatched, missing and externally
		// started workers do not.
		c := rapidFICtx{now: base, policy: UnreadQuietPolicy{HideBackgroundUnread: true}, ownerMsg: map[string]rapidFIOwnerMsg{}}
		mkCreation := func(id string) rapidFIQuietSpec {
			sp := cleanSpec(id)
			sp.sourceKind, sp.startedByPersona, sp.creationID, sp.agentIntroduced = proto.SourceRuntime, true, "todo_1", true
			c.ownerMsg[id] = rapidFIOwnerMsg{known: true}
			return sp
		}
		activeTodo := mkCreation("bg_create_todo")
		activeTodo.todoID = "todo_1"
		completedTodo := mkCreation("bg_create_completed")
		completedTodo.completedTodoID = "todo_1"
		cancelledTodo := mkCreation("bg_create_cancelled")
		cancelledTodo.todoID, cancelledTodo.todoCancelled = "todo_1", true
		mismatchTodo := mkCreation("bg_create_mismatch")
		mismatchTodo.todoID, mismatchTodo.scheduledRun, mismatchTodo.wokeByTask = "todo_other", true, true
		missingTodo := mkCreation("bg_create_missing")
		missingTodo.scheduledRun, missingTodo.wokeByTask = true, true
		external := cleanSpec("bg_create_external")
		external.sourceKind, external.runtimeDispatch, external.creationID = proto.SourceRuntime, true, "todo_1"
		c.ownerMsg[external.id] = rapidFIOwnerMsg{known: true}

		activeRow := activeTodo.session()
		if !BackgroundUnread(&activeRow) {
			t.Fatal("BackgroundUnread rejected a matching active CreationID todo")
		}
		completedRow := completedTodo.session()
		if !BackgroundUnread(&completedRow) {
			t.Fatal("BackgroundUnread rejected a matching completed CreationID todo")
		}
		cancelledRow := cancelledTodo.session()
		if BackgroundUnread(&cancelledRow) {
			t.Fatal("BackgroundUnread accepted a cancelled CreationID todo")
		}
		mismatchRow := mismatchTodo.session()
		if BackgroundUnread(&mismatchRow) {
			t.Fatal("BackgroundUnread accepted a mismatched CreationID todo")
		}
		missingRow := missingTodo.session()
		if BackgroundUnread(&missingRow) {
			t.Fatal("BackgroundUnread accepted a missing CreationID todo")
		}
		externalRow := external.session()
		if BackgroundUnread(&externalRow) {
			t.Fatal("BackgroundUnread accepted an external worker with CreationID")
		}
		checkSession(t, c, []proto.Session{activeRow, completedRow, cancelledRow, mismatchRow, missingRow, externalRow})
	}
	// ShouldQuietUnread on nil session and policy-off contexts.
	if ShouldQuietUnread(nil, UnreadQuietContext{}) {
		t.Fatal("nil session folded")
	}
	off := cleanSpec("off")
	if ShouldQuietUnread(&proto.Session{}, UnreadQuietContext{}) {
		t.Fatal("policy-off context folded")
	}
	_ = off
	// Legacy UnreadQuietContext constructor callers with nil callbacks.
	row := cleanSpec("nilcb").session()
	if ShouldQuietUnread(&row, NewUnreadQuietContext(time.Time{}, UnreadQuietPolicy{HideRoutineTaskUnread: true}, nil, nil, nil, nil)) {
		t.Fatal("nil ownerMsgAt folded a task row")
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(rt, "nSessions")
		specs := make([]rapidFIQuietSpec, 0, n)
		list := make([]proto.Session, 0, n)
		ids := make([]string, 0, n)
		for i := range n {
			sp := rapidFIDrawQuietSpec(rt, fmt.Sprintf("s%d", i), base, cleanIdx)
			specs = append(specs, sp)
			list = append(list, sp.session())
			ids = append(ids, sp.id)
		}
		c := rapidFIDrawCtx(rt, "ctx", base, ids)
		// Align delivered matcher times with each session's UpdatedAt.
		for _, sp := range specs {
			if d, ok := c.delivered[sp.id]; ok && rapid.Bool().Draw(rt, "align"+sp.id) {
				d.at = sp.updatedAt
				c.delivered[sp.id] = d
			}
		}
		checkSession(rt, c, list)
	})
	hits.require(t, "reason_background", "reason_delivered", "reason_routine_task", "reason_origin", "reason_prefix",
		"reason_settled", "classify_not_folded", "background_unread_true", "project_folded", "project_explicit_false",
		"project_unset", "due_zero", "due_future", "due_boundary_settles", "bgproj_folded", "bgproj_false", "bgproj_unset",
		"bgproj_disabled", "veto_witnesses", "bg_creation_todo_match", "bg_creation_completed_match",
		"bg_creation_todo_cancelled", "bg_creation_todo_mismatch", "bg_creation_missing_todo", "bg_creation_external")
}

// ---- Fold placement model ----

type rapidFIFoldSpec struct {
	machine               string
	id                    string
	state                 string
	isSubagent            bool
	parentSessionID       string
	askingParentSessionID string
	rootSessionID         string
	parentAgentID         string
	parentMachineID       string
	assistant             bool
	archived              bool
	hiddenByDirectory     bool
	hidden                bool
	spaceKind             string
	spaceID               string
	slotID                string
	paneIndex             *int
	todoID                string
	todoOrigin            string
}

func (sp rapidFIFoldSpec) session() proto.Session {
	s := proto.Session{
		MachineID: sp.machine, SessionID: sp.id, State: sp.state, IsSubagent: sp.isSubagent,
		ParentSessionID: sp.parentSessionID, RootSessionID: sp.rootSessionID,
		Assistant: sp.assistant, Archived: sp.archived, SpaceKind: sp.spaceKind, SpaceID: sp.spaceID, SlotID: sp.slotID,
		PaneIndex: sp.paneIndex,
	}
	if sp.parentAgentID != "" {
		s.SetParentAgentID(sp.parentAgentID)
	}
	if sp.parentMachineID != "" {
		s.SetParentMachineID(sp.parentMachineID)
	}
	if sp.askingParentSessionID != "" {
		s.SetAskingParentSessionID(sp.askingParentSessionID)
	}
	if sp.hiddenByDirectory {
		s.SetHiddenByDirectory(true)
	}
	if sp.todoID != "" {
		s.Todo = &proto.TodoRef{ID: sp.todoID}
	}
	return s
}

func rapidFIFoldListed(s rapidFIFoldSpec, hidden map[string]bool) bool {
	return (!s.archived || s.assistant) && !s.hiddenByDirectory && !hidden[s.id]
}

func rapidFIFoldChild(s rapidFIFoldSpec) bool {
	return s.isSubagent || s.parentSessionID != "" || s.askingParentSessionID != "" ||
		(s.rootSessionID != "" && s.rootSessionID != s.id)
}

type rapidFIRef struct {
	machine string
	idx     int
}

type rapidFIFoldModel struct {
	under        map[string]string
	underMachine map[string]string
	as           map[string]string
	side         map[string]string
	via          map[string][]string
	children     map[string]proto.SessionChildren
	todoLinked   map[string]proto.SessionChildren
}

func rapidFIFoldOracle(tb rapidFITB, machines map[string][]rapidFIFoldSpec, hidden map[string]map[string]bool, todoOrigins map[string]string, hits rapidFIHits) rapidFIFoldModel {
	tb.Helper()
	var model rapidFIFoldModel
	at := map[string]map[string]int{}
	sides := map[string]map[int]int{}
	leads := map[string]map[int]int{}
	type tabKey struct{ kind, space, slot string }
	for m, list := range machines {
		idx := map[string]int{}
		for i := range list {
			s := list[i]
			if _, dup := idx[s.id]; !dup && rapidFIFoldListed(s, hidden[m]) {
				idx[s.id] = i
			}
		}
		at[m] = idx
		counted := func(i int) bool { j, ok := idx[list[i].id]; return ok && j == i }
		sides[m] = map[int]int{}
		for i := range list {
			s := list[i]
			if s.parentAgentID == "" || s.parentAgentID == s.id || rapidFIFoldChild(s) || !counted(i) {
				continue
			}
			if j, ok := idx[s.parentAgentID]; ok && j != i && s.assistant == list[j].assistant {
				sides[m][i] = j
				hits.hit("fold_side_pair")
			}
		}
		leads[m] = map[int]int{}
		leadOf := map[tabKey]int{}
		member := func(i int) (tabKey, bool) {
			s := list[i]
			if _, isSide := sides[m][i]; isSide {
				return tabKey{}, false // a side is in no tab team (fold.go tabLeads counted excludes sides)
			}
			if s.assistant || s.id == "" || s.spaceID == "" || s.slotID == "" || rapidFIFoldChild(s) ||
				s.state == proto.StateOffline || !counted(i) {
				return tabKey{}, false
			}
			return tabKey{s.spaceKind, s.spaceID, s.slotID}, true
		}
		for i := range list {
			if list[i].paneIndex == nil || *list[i].paneIndex != 0 {
				continue
			}
			if k, ok := member(i); ok {
				if _, two := leadOf[k]; two {
					leadOf[k] = -1
					hits.hit("fold_tab_multiple_leads")
				} else {
					leadOf[k] = i
					hits.hit("fold_tab_lead")
				}
			}
		}
		for i := range list {
			k, ok := member(i)
			if !ok {
				continue
			}
			if j, has := leadOf[k]; has && j >= 0 && j != i {
				leads[m][i] = j
				hits.hit("fold_worker")
			}
		}
	}
	parentOf := func(ref rapidFIRef) (rapidFIRef, bool) {
		list := machines[ref.machine]
		s := list[ref.idx]
		if !rapidFIFoldChild(s) {
			if j, ok := sides[ref.machine][ref.idx]; ok {
				return rapidFIRef{ref.machine, j}, true
			}
			if j, ok := leads[ref.machine][ref.idx]; ok {
				return rapidFIRef{ref.machine, j}, true
			}
			return rapidFIRef{}, false
		}
		pm := s.parentMachineID
		if pm == "" {
			pm = ref.machine
		}
		if s.parentSessionID != "" {
			if j, ok := at[pm][s.parentSessionID]; ok && (pm != ref.machine || j != ref.idx) {
				hits.hit("fold_parent_session")
				return rapidFIRef{pm, j}, true
			}
		}
		if s.askingParentSessionID != "" {
			if j, ok := at[pm][s.askingParentSessionID]; ok && (pm != ref.machine || j != ref.idx) {
				hits.hit("fold_asking_parent")
				return rapidFIRef{pm, j}, true
			}
		}
		if pm == ref.machine {
			root := s.rootSessionID
			if root == s.id {
				root = ""
			}
			if root != "" {
				if j, ok := at[ref.machine][root]; ok && j != ref.idx {
					hits.hit("fold_root_parent")
					return rapidFIRef{ref.machine, j}, true
				}
			}
		}
		return rapidFIRef{}, false
	}
	for m, list := range machines {
		for i := range list {
			if at[m][list[i].id] != i || !rapidFIFoldListed(list[i], hidden[m]) {
				continue
			}
			start := rapidFIRef{m, i}
			top := start
			path := []rapidFIRef{start}
			for {
				p, ok := parentOf(top)
				if !ok {
					break
				}
				if slices.Contains(path, p) {
					top = start
					hits.hit("fold_cycle")
					break
				}
				path = append(path, p)
				top = p
			}
			if top == start {
				if rapidFIFoldChild(list[i]) && list[i].parentMachineID != "" &&
					(list[i].machine == "" || list[i].parentMachineID != list[i].machine) {
					hits.hit("fold_cross_machine_single")
				}
				continue
			}
			id := list[i].id
			rootID := machines[top.machine][top.idx].id
			if model.under == nil {
				model.under = map[string]string{}
			}
			model.under[id] = rootID
			if top.machine != m {
				if model.underMachine == nil {
					model.underMachine = map[string]string{}
				}
				model.underMachine[id] = top.machine
				hits.hit("fold_cross_machine")
			}
			var between []string
			for _, p := range path[1 : len(path)-1] {
				if p.machine == m {
					between = append(between, machines[m][p.idx].id)
				}
			}
			if len(between) > 0 {
				if model.via == nil {
					model.via = map[string][]string{}
				}
				model.via[id] = between
				hits.hit("fold_via")
			}
			if model.children == nil {
				model.children = map[string]proto.SessionChildren{}
			}
			c := model.children[rootID]
			c.Total++
			switch list[i].state {
			case proto.StateWorking:
				c.Working++
				hits.hit("fold_child_working")
			case proto.StateNeedsYou:
				c.NeedsYou++
				hits.hit("fold_child_needs_you")
			}
			if list[i].todoID != "" && todoOrigins[list[i].todoID] == rootID &&
				(list[i].state == proto.StateWorking || list[i].state == proto.StateNeedsYou) {
				tl := model.todoLinked[rootID]
				if list[i].state == proto.StateWorking {
					tl.Working++
					hits.hit("fold_todo_linked_working")
				} else {
					tl.NeedsYou++
					hits.hit("fold_todo_linked_needs_you")
				}
				if model.todoLinked == nil {
					model.todoLinked = map[string]proto.SessionChildren{}
				}
				model.todoLinked[rootID] = tl
			}
			_, isSide := sides[m][i]
			_, isWorker := leads[m][i]
			if isWorker || isSide {
				if model.as == nil {
					model.as = map[string]string{}
				}
				if isSide {
					model.as[id] = proto.FoldedAsSide
					c.Sides++
					switch list[i].state {
					case proto.StateWorking:
						c.SidesWorking++
					case proto.StateNeedsYou:
						c.SidesNeedsYou++
					case proto.StateUnread:
						c.SidesUnread++
					}
					hits.hit("fold_side_child")
				} else {
					model.as[id] = proto.FoldedAsWorker
					c.Workers++
					hits.hit("fold_worker_child")
				}
				model.children[rootID] = c
				continue
			}
			model.children[rootID] = c
			if top.machine == m {
				for _, p := range path[1 : len(path)-1] {
					if p.machine == m {
						if _, ok := sides[m][p.idx]; ok {
							if model.side == nil {
								model.side = map[string]string{}
							}
							model.side[id] = machines[m][p.idx].id
							hits.hit("fold_through_side")
							break
						}
					}
				}
			}
		}
	}
	return model
}

func rapidFIFilterModel(m rapidFIFoldModel, owned map[string]bool) rapidFIFoldModel {
	var out rapidFIFoldModel
	pick := func(src map[string]string) map[string]string {
		var dst map[string]string
		for k, v := range src {
			if owned[k] {
				if dst == nil {
					dst = map[string]string{}
				}
				dst[k] = v
			}
		}
		return dst
	}
	out.under, out.underMachine, out.as, out.side = pick(m.under), pick(m.underMachine), pick(m.as), pick(m.side)
	for k, v := range m.via {
		if owned[k] {
			if out.via == nil {
				out.via = map[string][]string{}
			}
			out.via[k] = v
		}
	}
	for k, v := range m.children {
		if owned[k] {
			if out.children == nil {
				out.children = map[string]proto.SessionChildren{}
			}
			out.children[k] = v
		}
	}
	for k, v := range m.todoLinked {
		if owned[k] {
			if out.todoLinked == nil {
				out.todoLinked = map[string]proto.SessionChildren{}
			}
			out.todoLinked[k] = v
		}
	}
	return out
}

func rapidFICheckFold(tb rapidFITB, f Fold, m rapidFIFoldModel) {
	tb.Helper()
	if !maps.Equal(f.under, m.under) {
		tb.Fatalf("fold under = %v, want %v", f.under, m.under)
	}
	if !maps.Equal(f.underMachine, m.underMachine) {
		tb.Fatalf("fold underMachine = %v, want %v", f.underMachine, m.underMachine)
	}
	if !maps.Equal(f.as, m.as) {
		tb.Fatalf("fold as = %v, want %v", f.as, m.as)
	}
	if !maps.Equal(f.side, m.side) {
		tb.Fatalf("fold side = %v, want %v", f.side, m.side)
	}
	if len(f.via) != len(m.via) {
		tb.Fatalf("fold via = %v, want %v", f.via, m.via)
	}
	for k, want := range m.via {
		if !slices.Equal(f.via[k], want) {
			tb.Fatalf("fold via[%q] = %v, want %v", k, f.via[k], want)
		}
	}
	if len(f.children) != len(m.children) {
		tb.Fatalf("fold children keys = %d, want %d", len(f.children), len(m.children))
	}
	for k, want := range m.children {
		got, ok := f.children[k]
		if !ok || got == nil || *got != want {
			tb.Fatalf("fold children[%q] = %+v, want %+v", k, got, want)
		}
	}
	if !maps.Equal(f.todoLinked, m.todoLinked) {
		tb.Fatalf("fold todoLinked = %v, want %v", f.todoLinked, m.todoLinked)
	}
	// Under edges are acyclic and roots are never keys.
	for id, root := range f.under {
		if id == root {
			tb.Fatalf("fold under[%q] points to itself", id)
		}
		if _, rootFolded := f.under[root]; rootFolded {
			tb.Fatalf("fold root %q is itself folded", root)
		}
	}
}

func rapidFICheckApply(tb rapidFITB, f Fold, model rapidFIFoldModel, lists map[string][]proto.Session) {
	tb.Helper()
	for _, list := range lists {
		rows := append([]proto.Session(nil), list...)
		for pass := 0; pass < 2; pass++ {
			f.Apply(rows)
			for i := range rows {
				id := rows[i].SessionID
				if got, want := rows[i].FoldedUnder(), model.under[id]; got != want {
					tb.Fatalf("Apply(%q) FoldedUnder = %q, want %q", id, got, want)
				}
				if got, want := rows[i].FoldedUnderMachineID(), model.underMachine[id]; got != want {
					tb.Fatalf("Apply(%q) FoldedUnderMachineID = %q, want %q", id, got, want)
				}
				if got, want := rows[i].FoldedAs(), model.as[id]; got != want {
					tb.Fatalf("Apply(%q) FoldedAs = %q, want %q", id, got, want)
				}
				if got, want := rows[i].FoldedSide(), model.side[id]; got != want {
					tb.Fatalf("Apply(%q) FoldedSide = %q, want %q", id, got, want)
				}
				wantChildren := model.children[id]
				if got := rows[i].Children(); got != wantChildren {
					tb.Fatalf("Apply(%q) Children = %+v, want %+v", id, got, wantChildren)
				}
			}
		}
	}
	for id, want := range model.via {
		got := f.Via(id)
		if !slices.Equal(got, want) {
			tb.Fatalf("Via(%q) = %v, want %v", id, got, want)
		}
		if len(got) > 0 {
			got[0] = "mutated"
			if slices.Equal(f.Via(id), got) {
				tb.Fatalf("Via(%q) exposes internal storage", id)
			}
		}
	}
}

func rapidFICopyFold(f Fold) Fold {
	cp := Fold{
		under: maps.Clone(f.under), underMachine: maps.Clone(f.underMachine),
		as: maps.Clone(f.as), side: maps.Clone(f.side),
		via: map[string][]string{}, children: map[string]*proto.SessionChildren{},
		todoLinked: maps.Clone(f.todoLinked),
	}
	for k, v := range f.via {
		cp.via[k] = slices.Clone(v)
	}
	for k, v := range f.children {
		if v != nil {
			c := *v
			cp.children[k] = &c
		}
	}
	return cp
}

func rapidFICheckFoldEquivalence(tb rapidFITB, machines map[string][]rapidFIFoldSpec, hidden map[string]map[string]bool, todoOrigins map[string]string, hits rapidFIHits) {
	tb.Helper()
	lists := map[string][]proto.Session{}
	entriesTodos := map[string][]Entry{}
	hiddenLists := map[string][]proto.Session{}
	for m, specs := range machines {
		list := make([]proto.Session, len(specs))
		for i, sp := range specs {
			list[i] = sp.session()
		}
		lists[m] = list
		hiddenLists[m] = list
		entriesTodos[m] = EntriesWithTodos(list, hidden[m], todoOrigins)
	}
	modelNoTodo := rapidFIFoldOracle(tb, machines, hidden, nil, hits)
	modelTodo := rapidFIFoldOracle(tb, machines, hidden, todoOrigins, hits)
	owned := map[string]map[string]bool{}
	for m, specs := range machines {
		owned[m] = map[string]bool{}
		for _, sp := range specs {
			owned[m][sp.id] = true
		}
	}
	perMachineNoTodo := map[string]rapidFIFoldModel{}
	perMachineTodo := map[string]rapidFIFoldModel{}
	for m := range machines {
		perMachineNoTodo[m] = rapidFIFilterModel(modelNoTodo, owned[m])
		perMachineTodo[m] = rapidFIFilterModel(modelTodo, owned[m])
	}
	fleet := FoldFleet(lists, hidden)
	for m := range machines {
		f := fleet[m]
		rapidFICheckFold(tb, f, perMachineNoTodo[m])
		rapidFICheckApply(tb, f, perMachineNoTodo[m], map[string][]proto.Session{m: lists[m]})
	}
	fleetEntries := FoldFleetEntries(entriesTodos)
	for m := range machines {
		rapidFICheckFold(tb, fleetEntries[m], perMachineTodo[m])
	}
	if len(machines) == 1 {
		for m, list := range lists {
			plain := FoldSessions(list, hidden[m])
			rapidFICheckFold(tb, plain, perMachineNoTodo[m])
			if !SameRows(plain, fleet[m]) || !SamePlacement(plain, fleet[m]) {
				tb.Fatal("FoldSessions differs from FoldFleet for a single machine")
			}
			withTodos := FoldSessionsWithTodos(list, hidden[m], todoOrigins)
			rapidFICheckFold(tb, withTodos, perMachineTodo[m])
			// SameRows/SamePlacement and mutation sensitivity.
			cp := rapidFICopyFold(withTodos)
			if !SameRows(withTodos, cp) || !SamePlacement(withTodos, cp) {
				tb.Fatal("copied fold differs from original")
			}
			if len(cp.children) > 0 {
				for k := range cp.children {
					cp.children[k].Total++
					break
				}
				if !SamePlacement(withTodos, cp) || SameRows(withTodos, cp) {
					tb.Fatal("children-only mutation was not detected by SameRows")
				}
			}
			cp = rapidFICopyFold(withTodos)
			mutated := false
			for k := range cp.under {
				cp.under[k] = "changed"
				mutated = true
				break
			}
			if !mutated {
				for k := range cp.as {
					cp.as[k] = "changed"
					mutated = true
					break
				}
			}
			if !mutated {
				for k := range cp.underMachine {
					cp.underMachine[k] = "changed"
					mutated = true
					break
				}
			}
			if mutated && (SamePlacement(withTodos, cp) || SameRows(withTodos, cp)) {
				tb.Fatal("placement mutation was not detected by SamePlacement")
			}
		}
		// CrossParentMachines oracle.
		for m, list := range lists {
			want := map[string]bool{}
			for _, s := range list {
				pm := ""
				if s.Hierarchy != nil {
					pm = s.Hierarchy.ParentMachineID
				}
				if pm != "" && pm != m {
					want[pm] = true
				}
			}
			got := CrossParentMachines(m, list)
			if !maps.Equal(got, want) {
				tb.Fatalf("CrossParentMachines(%q) = %v, want %v", m, got, want)
			}
		}
	}
}

// TestRapidFoldSessionsAndFleet covers same-machine and cross-machine folding,
// rollups, placement, application and equivalence between the fold entry points.
func TestRapidFoldSessionsAndFleet(t *testing.T) {
	hits := rapidFIHits{}
	mk := func(machine, id string) rapidFIFoldSpec {
		return rapidFIFoldSpec{machine: machine, id: id, state: proto.StateIdle}
	}
	p0, p1, p2 := 0, 1, 2
	// Single-machine witness covering every fold branch.
	{
		r := mk("m0", "r")
		r.state = proto.StateWorking
		c1 := mk("m0", "c1")
		c1.parentSessionID, c1.state, c1.todoID = "r", proto.StateWorking, "todo_1"
		c2 := mk("m0", "c2")
		c2.parentSessionID, c2.state, c2.todoID = "c1", proto.StateNeedsYou, "todo_1"
		side := mk("m0", "s")
		side.parentAgentID = "c1"
		sideChild := mk("m0", "csd")
		sideChild.parentSessionID = "s"
		ask := mk("m0", "ask")
		ask.askingParentSessionID = "r"
		root := mk("m0", "rt")
		root.rootSessionID = "r"
		orphan := mk("m0", "o")
		x, y := mk("m0", "x"), mk("m0", "y")
		x.parentSessionID, y.parentSessionID = "y", "x"
		lead := mk("m0", "lead")
		lead.spaceID, lead.slotID, lead.paneIndex = "w", "t", &p0
		w1, w2 := mk("m0", "w1"), mk("m0", "w2")
		w1.spaceID, w1.slotID, w1.paneIndex = "w", "t", &p1
		w2.spaceID, w2.slotID, w2.paneIndex = "w", "t", &p2
		l1, l2 := mk("m0", "l1"), mk("m0", "l2")
		l1.spaceID, l1.slotID, l1.paneIndex = "w2", "t2", &p0
		l2.spaceID, l2.slotID, l2.paneIndex = "w2", "t2", &p0
		w3 := mk("m0", "w3")
		w3.spaceID, w3.slotID, w3.paneIndex = "w2", "t2", &p1
		hiddenRow := mk("m0", "h")
		hiddenRow.parentSessionID, hiddenRow.hidden = "r", true
		archAgent := mk("m0", "ag")
		archAgent.parentSessionID, archAgent.archived = "r", true
		archAsst := mk("m0", "asst")
		archAsst.parentSessionID, archAsst.archived, archAsst.assistant = "r", true, true
		dup := r
		sideMismatchParent := mk("m0", "ap")
		sideMismatchParent.assistant = true
		sideMismatch := mk("m0", "sm")
		sideMismatch.parentAgentID = "ap" // assistant kind mismatch (false vs true)
		crossSingle := mk("m0", "cm")
		crossSingle.parentSessionID, crossSingle.parentMachineID = "r", "m1"
		machines := map[string][]rapidFIFoldSpec{
			"m0": {r, c1, c2, side, sideChild, ask, root, orphan, x, y, lead, w1, w2, l1, l2, w3, hiddenRow, archAgent, archAsst, dup, sideMismatchParent, sideMismatch, crossSingle},
		}
		hidden := map[string]map[string]bool{"m0": {"h": true}}
		origins := map[string]string{"todo_1": "r"}
		rapidFICheckFoldEquivalence(t, machines, hidden, origins, hits)
		hits.hit("fold_witness_single")
	}
	// Two-machine witness with cross-machine parents and same-machine via.
	{
		a := mk("m0", "a")
		a.parentSessionID, a.parentMachineID = "b", "m1"
		b := mk("m1", "b")
		b.parentSessionID, b.parentMachineID = "c", "m1"
		c := mk("m1", "c")
		c.state = proto.StateWorking
		d := mk("m0", "d")
		d.parentSessionID = "f"
		f := mk("m0", "f")
		f.parentSessionID, f.parentMachineID = "e", "m1"
		e := mk("m1", "e")
		e.state = proto.StateNeedsYou
		machines := map[string][]rapidFIFoldSpec{"m0": {a, d, f}, "m1": {b, c, e}}
		rapidFICheckFoldEquivalence(t, machines, nil, nil, hits)
		hits.hit("fold_witness_fleet")
	}
	// Side session in a tab's first pane is excluded from the tab team: P is the
	// lead, S (side of P, pane 0) folds as P's side, and W (same tab, pane 1)
	// folds as P's worker.
	{
		tabP0, tabP1 := 0, 1
		p := mk("m0", "tp")
		p.spaceKind, p.spaceID, p.slotID, p.paneIndex = "herdr", "tw", "tt", &tabP0
		s := mk("m0", "ts")
		s.spaceKind, s.spaceID, s.slotID, s.paneIndex, s.parentAgentID = "herdr", "tw", "tt", &tabP0, "tp"
		w := mk("m0", "tw")
		w.spaceKind, w.spaceID, w.slotID, w.paneIndex = "herdr", "tw", "tt", &tabP1
		machines := map[string][]rapidFIFoldSpec{"m0": {p, s, w}}
		rapidFICheckFoldEquivalence(t, machines, nil, nil, hits)
		list := []proto.Session{p.session(), s.session(), w.session()}
		f := FoldSessions(list, nil)
		if f.under["ts"] != "tp" || f.as["ts"] != proto.FoldedAsSide {
			t.Fatalf("side session placement = under %q as %q, want tp/side", f.under["ts"], f.as["ts"])
		}
		if f.under["tw"] != "tp" || f.as["tw"] != proto.FoldedAsWorker {
			t.Fatalf("tab worker placement = under %q as %q, want tp/worker", f.under["tw"], f.as["tw"])
		}
		if _, ok := f.under["tp"]; ok {
			t.Fatal("tab lead unexpectedly folded")
		}
		hits.hit("fold_witness_side_tab_team")
	}

	machineNames := []string{"m0", "m1"}
	states := []string{proto.StateIdle, proto.StateWorking, proto.StateNeedsYou, proto.StateUnread, proto.StateOffline}
	rapid.Check(t, func(rt *rapid.T) {
		nMachines := rapid.IntRange(1, 2).Draw(rt, "nMachines")
		machines := map[string][]rapidFIFoldSpec{}
		hidden := map[string]map[string]bool{}
		origins := map[string]string{}
		var allIDs []string
		var allMachines []string
		rowCounts := make([]int, nMachines)
		for mi := range nMachines {
			m := machineNames[mi]
			n := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("nRows%d", mi))
			rowCounts[mi] = n
			for i := range n {
				allIDs = append(allIDs, fmt.Sprintf("%s-s%d", m, i))
				allMachines = append(allMachines, m)
			}
		}
		for mi := range nMachines {
			m := machineNames[mi]
			n := rowCounts[mi]
			specs := make([]rapidFIFoldSpec, 0, n)
			for i := range n {
				id := fmt.Sprintf("%s-s%d", m, i)
				sp := rapidFIFoldSpec{
					machine: m, id: id,
					state:             states[rapid.IntRange(0, len(states)-1).Draw(rt, fmt.Sprintf("state%d_%d", mi, i))],
					isSubagent:        rapid.Bool().Draw(rt, fmt.Sprintf("subagent%d_%d", mi, i)),
					assistant:         rapid.Bool().Draw(rt, fmt.Sprintf("assistant%d_%d", mi, i)),
					archived:          rapid.Bool().Draw(rt, fmt.Sprintf("archived%d_%d", mi, i)),
					hiddenByDirectory: rapid.Bool().Draw(rt, fmt.Sprintf("hiddenDir%d_%d", mi, i)),
					hidden:            rapid.Bool().Draw(rt, fmt.Sprintf("hidden%d_%d", mi, i)),
					spaceKind:         []string{"", "herdr"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("spaceKind%d_%d", mi, i))],
					spaceID:           []string{"", "w0"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("spaceID%d_%d", mi, i))],
					slotID:            []string{"", "t0"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("slotID%d_%d", mi, i))],
				}
				pickID := func(label string) string {
					if rapid.Bool().Draw(rt, fmt.Sprintf("%sSet%d_%d", label, mi, i)) && len(allIDs) > 0 {
						return allIDs[rapid.IntRange(0, len(allIDs)-1).Draw(rt, fmt.Sprintf("%sPick%d_%d", label, mi, i))]
					}
					return ""
				}
				sp.parentSessionID = pickID("parent")
				sp.askingParentSessionID = pickID("asking")
				sp.rootSessionID = pickID("root")
				sp.parentAgentID = pickID("agentParent")
				if len(allMachines) > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("parentMachine%d_%d", mi, i)) {
					sp.parentMachineID = allMachines[rapid.IntRange(0, len(allMachines)-1).Draw(rt, fmt.Sprintf("parentMachinePick%d_%d", mi, i))]
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("pane%d_%d", mi, i)) {
					v := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("paneVal%d_%d", mi, i))
					sp.paneIndex = &v
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("todo%d_%d", mi, i)) {
					sp.todoID = []string{"todo_0", "todo_1"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("todoVal%d_%d", mi, i))]
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("todoOrigin%d_%d", mi, i)) && len(allIDs) > 0 {
					origins[fmt.Sprintf("todo_%d", rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("todoOriginKey%d_%d", mi, i)))] = allIDs[rapid.IntRange(0, len(allIDs)-1).Draw(rt, fmt.Sprintf("todoOriginPick%d_%d", mi, i))]
				}
				specs = append(specs, sp)
			}
			machines[m] = specs
			hm := map[string]bool{}
			for _, sp := range specs {
				if sp.hidden {
					hm[sp.id] = true
				}
			}
			if len(hm) > 0 {
				hidden[m] = hm
			}
		}
		rapidFICheckFoldEquivalence(rt, machines, hidden, origins, hits)
	})
	hits.require(t, "fold_parent_session", "fold_asking_parent", "fold_root_parent", "fold_cycle", "fold_cross_machine",
		"fold_via", "fold_child_working", "fold_child_needs_you", "fold_todo_linked_working", "fold_todo_linked_needs_you",
		"fold_side_pair", "fold_side_child", "fold_tab_lead", "fold_tab_multiple_leads", "fold_worker", "fold_worker_child",
		"fold_through_side", "fold_cross_machine_single", "fold_witness_single", "fold_witness_fleet", "fold_witness_side_tab_team")
}

// ---- Assistant protection, due ordering and visibility ----

func rapidFIProtectedOracle(id, mainID, supervisorID, mainTitle string, cfgPinned []assistantwire.ConversationPin,
	profile *assistantwire.Profile, repReady, cfgKnown, inBook, inbox, originWork bool, v assistantwire.SessionView) (bool, bool) {
	if !repReady || (profile != nil && profile.BackgroundSupervisor == nil) || (!cfgKnown && profile == nil) {
		return true, false
	}
	if mainID != "" && id == mainID || profile != nil && profile.Main != "" && id == profile.Main ||
		supervisorID != "" && id == supervisorID ||
		profile != nil && profile.BackgroundSupervisor != nil && *profile.BackgroundSupervisor != "" && id == *profile.BackgroundSupervisor ||
		inbox || originWork {
		return true, true
	}
	for _, p := range cfgPinned {
		if string(p.ConversationID) == id {
			return true, true
		}
	}
	if profile != nil && slices.Contains(profile.PinnedConversations, id) {
		return true, true
	}
	if !inBook {
		return true, false
	}
	if v.Title == mainTitle || v.Direction != nil || v.Supervising {
		return true, true
	}
	switch v.Origin {
	case "task", "lark_agent", "extension", "spawned":
		return false, true
	default:
		return true, true
	}
}

func TestRapidAssistantProtectedAndVisibility(t *testing.T) {
	hits := rapidFIHits{}
	sup := "sup-1"
	emptySup := ""
	checkProtected := func(tb rapidFITB, id, mainID, supervisorID, mainTitle string, cfgPinned []assistantwire.ConversationPin,
		profile *assistantwire.Profile, repReady, cfgKnown, inBook, inbox, originWork bool, v assistantwire.SessionView) {
		tb.Helper()
		gotP, gotK := AssistantProtected(id, mainID, supervisorID, mainTitle, cfgPinned, profile, repReady, cfgKnown, inBook, inbox, originWork, v)
		wantP, wantK := rapidFIProtectedOracle(id, mainID, supervisorID, mainTitle, cfgPinned, profile, repReady, cfgKnown, inBook, inbox, originWork, v)
		if gotP != wantP || gotK != wantK {
			tb.Fatalf("AssistantProtected = (%v, %v), want (%v, %v) [id=%q main=%q sup=%q title=%q pinned=%v profile=%+v ready=%v cfgKnown=%v inBook=%v inbox=%v originWork=%v view=%+v]",
				gotP, gotK, wantP, wantK, id, mainID, supervisorID, mainTitle, cfgPinned, profile, repReady, cfgKnown, inBook, inbox, originWork, v)
		}
		if gotP && !gotK {
			hits.hit("protected_unknown")
		} else if gotP {
			hits.hit("protected_known")
		} else {
			hits.hit("protected_open")
		}
	}
	// Deterministic witnesses.
	taskView := assistantwire.SessionView{Origin: "task"}
	channelView := assistantwire.SessionView{Origin: "channel"}
	checkProtected(t, "task-1", "local-main", "", "Persona", nil, &assistantwire.Profile{Main: "main-1"}, true, true, true, false, false, taskView)
	checkProtected(t, "task-1", "", "", "Persona", nil, &assistantwire.Profile{Main: "main-1"}, true, false, true, false, false, taskView)
	checkProtected(t, sup, "", "", "Persona", nil, &assistantwire.Profile{Main: "main-1", BackgroundSupervisor: &sup}, true, false, true, false, false, taskView)
	checkProtected(t, "pin-cfg", "main-1", "", "Persona", []assistantwire.ConversationPin{{ConversationID: "pin-cfg"}}, nil, true, true, true, false, false, taskView)
	checkProtected(t, "pin-prof", "", "", "Persona", nil, &assistantwire.Profile{Main: "main-1", BackgroundSupervisor: &emptySup, PinnedConversations: []string{"pin-prof"}}, true, false, true, false, false, taskView)
	checkProtected(t, "feishu-dm", "main-1", "", "Persona", nil, nil, true, true, true, false, false, channelView)
	checkProtected(t, "task-ok", "main-1", "", "Persona", nil, nil, true, true, true, false, false, taskView)
	checkProtected(t, "task-ok", "main-1", "", "Persona", nil, nil, true, true, false, false, false, taskView)
	checkProtected(t, "main", "main", "", "Persona", nil, nil, true, true, true, false, false, taskView)
	checkProtected(t, "x", "", "", "Persona", nil, nil, true, true, true, true, false, taskView)
	checkProtected(t, "x", "", "", "Persona", nil, nil, true, true, true, false, true, taskView)
	checkProtected(t, "x", "", "", "Persona", nil, nil, true, true, true, false, false, assistantwire.SessionView{Title: "Persona"})
	checkProtected(t, "x", "", "", "Persona", nil, nil, true, true, true, false, false, assistantwire.SessionView{Supervising: true})
	checkProtected(t, "x", "", "", "Persona", nil, nil, true, true, true, false, false, assistantwire.SessionView{Direction: &proto.Direction{}})
	checkProtected(t, "x", "", "", "Persona", nil, nil, true, true, true, false, false, assistantwire.SessionView{Origin: "user"})

	checkDue := func(tb rapidFITB, a, b time.Time) {
		tb.Helper()
		got := EarliestDue(a, b)
		ar, br := a.Round(0), b.Round(0)
		var want time.Time
		switch {
		case ar.IsZero():
			want = br
		case br.IsZero() || ar.Before(br):
			want = ar
		default:
			want = br
		}
		if !got.Equal(want) || strings.Contains(got.String(), "m=") {
			tb.Fatalf("EarliestDue(%v, %v) = %v, want %v", a, b, got, want)
		}
		if !got.Equal(EarliestDue(b, a)) {
			tb.Fatalf("EarliestDue not commutative: %v vs %v", got, EarliestDue(b, a))
		}
		if got.IsZero() {
			hits.hit("due_earliest_zero")
		} else {
			hits.hit("due_earliest_set")
		}
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	checkDue(t, time.Time{}, time.Time{})
	checkDue(t, now, time.Time{})
	checkDue(t, time.Time{}, now)
	checkDue(t, now.Add(time.Minute), now)
	checkDue(t, time.Now(), time.Now().Add(time.Minute))

	checkFilter := func(tb rapidFITB, machine string, list []proto.Session, hide map[[2]string]bool, review map[string]bool) {
		tb.Helper()
		got := FilterVisibleSessions(machine, list, hide, review)
		var want []proto.Session
		for _, s := range list {
			if !hide[[2]string{machine, s.SessionID}] && !review[cmp.Or(s.WorkspaceCwd, s.Cwd)] {
				want = append(want, s)
			}
		}
		if len(got) != len(want) {
			tb.Fatalf("FilterVisibleSessions len = %d, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i].SessionID != want[i].SessionID {
				tb.Fatalf("FilterVisibleSessions[%d] = %q, want %q", i, got[i].SessionID, want[i].SessionID)
			}
		}
		if len(hide) == 0 && len(review) == 0 && len(list) > 0 && &got[0] != &list[0] {
			tb.Fatal("FilterVisibleSessions copied the list when nothing was hidden")
		}
		if len(got) == len(list) {
			hits.hit("filter_all_visible")
		} else if len(got) == 0 {
			hits.hit("filter_none_visible")
		} else {
			hits.hit("filter_partial")
		}
	}
	sessions := []proto.Session{
		{SessionID: "a", Cwd: "/a"},
		{SessionID: "b", Cwd: "/b", WorkspaceCwd: "/wb"},
		{SessionID: "c", Cwd: "/c"},
	}
	checkFilter(t, "mac", sessions, nil, nil)
	checkFilter(t, "mac", sessions, map[[2]string]bool{{"mac", "a"}: true}, nil)
	checkFilter(t, "mac", sessions, nil, map[string]bool{"/wb": true})
	checkFilter(t, "pc", sessions, map[[2]string]bool{{"mac", "a"}: true}, nil)
	checkFilter(t, "mac", sessions, map[[2]string]bool{{"mac", "a"}: true, {"mac", "b"}: true, {"mac", "c"}: true}, nil)

	ids := []string{"", "main", "sup", "pin", "x", "y"}
	origins := []string{"", "task", "lark_agent", "extension", "spawned", "user", "inbox", "channel", "other"}
	rapid.Check(t, func(rt *rapid.T) {
		id := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "id")]
		mainID := []string{"", "main"}[rapid.IntRange(0, 1).Draw(rt, "mainID")]
		supervisorID := []string{"", "sup", "main"}[rapid.IntRange(0, 2).Draw(rt, "supervisorID")]
		mainTitle := []string{"Persona", "Main"}[rapid.IntRange(0, 1).Draw(rt, "mainTitle")]
		var cfgPinned []assistantwire.ConversationPin
		if rapid.Bool().Draw(rt, "cfgPinned") {
			cfgPinned = append(cfgPinned, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "cfgPinnedID")])})
		}
		var profile *assistantwire.Profile
		if rapid.Bool().Draw(rt, "hasProfile") {
			p := &assistantwire.Profile{Main: []string{"", "main", "other"}[rapid.IntRange(0, 2).Draw(rt, "profileMain")]}
			if rapid.Bool().Draw(rt, "hasSupervisor") {
				v := []string{"", "sup", "other"}[rapid.IntRange(0, 2).Draw(rt, "profileSupervisor")]
				p.BackgroundSupervisor = &v
			}
			if rapid.Bool().Draw(rt, "hasPinned") {
				p.PinnedConversations = []string{ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "profilePinnedID")]}
			}
			profile = p
		}
		v := assistantwire.SessionView{
			Title:  []string{"Persona", "Main", "Other"}[rapid.IntRange(0, 2).Draw(rt, "viewTitle")],
			Origin: origins[rapid.IntRange(0, len(origins)-1).Draw(rt, "viewOrigin")],
		}
		if rapid.Bool().Draw(rt, "direction") {
			v.Direction = &proto.Direction{}
		}
		v.Supervising = rapid.Bool().Draw(rt, "supervising")
		checkProtected(rt, id, mainID, supervisorID, mainTitle, cfgPinned, profile,
			rapid.Bool().Draw(rt, "repReady"), rapid.Bool().Draw(rt, "cfgKnown"), rapid.Bool().Draw(rt, "inBook"),
			rapid.Bool().Draw(rt, "inbox"), rapid.Bool().Draw(rt, "originWork"), v)

		// EarliestDue randomized including monotonic readings.
		mono := time.Now()
		choices := []time.Time{time.Time{}, now, now.Add(time.Minute), now.Add(-time.Minute), mono, mono.Add(time.Second)}
		a := choices[rapid.IntRange(0, len(choices)-1).Draw(rt, "dueA")]
		b := choices[rapid.IntRange(0, len(choices)-1).Draw(rt, "dueB")]
		checkDue(rt, a, b)
		if c := choices[rapid.IntRange(0, len(choices)-1).Draw(rt, "dueC")]; !EarliestDue(EarliestDue(a, b), c).Equal(EarliestDue(a, EarliestDue(b, c))) {
			rt.Fatal("EarliestDue is not associative")
		}

		// FilterVisibleSessions randomized.
		machine := []string{"mac", "pc"}[rapid.IntRange(0, 1).Draw(rt, "machine")]
		n := rapid.IntRange(0, 4).Draw(rt, "nVisible")
		list := make([]proto.Session, 0, n)
		hide := map[[2]string]bool{}
		review := map[string]bool{}
		for i := range n {
			cwd := []string{"/a", "/b", "/c"}[rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cwd%d", i))]
			ws := ""
			if rapid.Bool().Draw(rt, fmt.Sprintf("ws%d", i)) {
				ws = []string{"/wa", "/wb"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("wsVal%d", i))]
			}
			s := proto.Session{SessionID: fmt.Sprintf("s%d", i), Cwd: cwd, WorkspaceCwd: ws}
			list = append(list, s)
			if rapid.Bool().Draw(rt, fmt.Sprintf("hide%d", i)) {
				hide[[2]string{[]string{"mac", "pc"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("hideMachine%d", i))], s.SessionID}] = true
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("review%d", i)) {
				review[cwd] = true
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("reviewWs%d", i)) {
				review[ws] = true
			}
		}
		checkFilter(rt, machine, list, hide, review)
	})
	hits.require(t, "protected_unknown", "protected_known", "protected_open", "due_earliest_zero", "due_earliest_set",
		"filter_all_visible", "filter_none_visible", "filter_partial")
}

// rapidFICloneInteractions deep-copies the exported reference fields of a
// snapshot so a callee must leave the caller's slice and values untouched.
func rapidFICloneInteractions(in []proto.Interaction) []proto.Interaction {
	if in == nil {
		return nil
	}
	out := make([]proto.Interaction, len(in))
	for i, ix := range in {
		cp := ix
		cp.NativeQuestionIndices = slices.Clone(ix.NativeQuestionIndices)
		if ix.SeenAt != nil {
			v := *ix.SeenAt
			cp.SeenAt = &v
		}
		cp.Questions = slices.Clone(ix.Questions)
		cp.ContextView = slices.Clone(ix.ContextView)
		if ix.ReviewCount != nil {
			v := *ix.ReviewCount
			cp.ReviewCount = &v
		}
		if ix.ReviewBlockingCount != nil {
			v := *ix.ReviewBlockingCount
			cp.ReviewBlockingCount = &v
		}
		cp.ToolInput = slices.Clone(ix.ToolInput)
		if ix.GatedCommand != nil {
			v := *ix.GatedCommand
			cp.GatedCommand = &v
		}
		if ix.MessagePreview != nil {
			v := *ix.MessagePreview
			cp.MessagePreview = &v
		}
		cp.SenderOptions = slices.Clone(ix.SenderOptions)
		if ix.LintReport != nil {
			v := *ix.LintReport
			cp.LintReport = &v
		}
		if ix.Elicitation != nil {
			v := *ix.Elicitation
			cp.Elicitation = &v
		}
		if ix.Dialog != nil {
			v := *ix.Dialog
			cp.Dialog = &v
		}
		cp.Fields = slices.Clone(ix.Fields)
		cp.OwnerApprovalPhrases = slices.Clone(ix.OwnerApprovalPhrases)
		cp.AlwaysKeys = slices.Clone(ix.AlwaysKeys)
		cp.FamilyKeys = slices.Clone(ix.FamilyKeys)
		if ix.AlwaysHonored != nil {
			v := *ix.AlwaysHonored
			cp.AlwaysHonored = &v
		}
		cp.AutoAllowOptions = slices.Clone(ix.AutoAllowOptions)
		if ix.Delegate != nil {
			v := *ix.Delegate
			v.Links = slices.Clone(ix.Delegate.Links)
			if ix.Delegate.Deadline != nil {
				d := *ix.Delegate.Deadline
				v.Deadline = &d
			}
			cp.Delegate = &v
		}
		if ix.Suggestion != nil {
			v := *ix.Suggestion
			cp.Suggestion = &v
		}
		if ix.Deadline != nil {
			v := *ix.Deadline
			cp.Deadline = &v
		}
		if ix.Reversible != nil {
			v := *ix.Reversible
			cp.Reversible = &v
		}
		out[i] = cp
	}
	return out
}

// ---- Pending card projections ----

func TestRapidPendingCardsProjection(t *testing.T) {
	hits := rapidFIHits{}
	// CardsOn.
	type pendingCard struct {
		machine string
		ix      proto.Interaction
	}
	checkCardsOn := func(tb rapidFITB, machine string, pending map[string]pendingCard) {
		tb.Helper()
		got := CardsOn(machine, pending, func(p pendingCard) proto.Interaction { return p.ix })
		var want []string
		for _, p := range pending {
			if p.machine == machine {
				want = append(want, p.ix.ID)
			}
		}
		var gotIDs []string
		for _, ix := range got {
			if ix.MachineID != machine {
				tb.Fatalf("CardsOn(%q) returned card on %q", machine, ix.MachineID)
			}
			gotIDs = append(gotIDs, ix.ID)
		}
		slices.Sort(want)
		slices.Sort(gotIDs)
		if !slices.Equal(gotIDs, want) {
			tb.Fatalf("CardsOn(%q) = %v, want %v", machine, gotIDs, want)
		}
		if len(want) == 0 {
			hits.hit("cards_on_empty")
		} else {
			hits.hit("cards_on_nonempty")
		}
	}
	checkCardsOn(t, "mac", map[string]pendingCard{"a": {"mac", proto.Interaction{ID: "a", MachineID: "mac"}}, "b": {"pc", proto.Interaction{ID: "b", MachineID: "pc"}}})
	checkCardsOn(t, "pc", map[string]pendingCard{"a": {"mac", proto.Interaction{ID: "a", MachineID: "mac"}}})
	checkCardsOn(t, "mac", nil)

	// CardTodos and TellCards.
	type runEntry struct{ session, todo string }
	runsList := []runEntry{{"s1", "now"}, {"s1", "before"}, {"s1", "now"}, {"s2", "other"}}
	var runs spacework.Runs
	for _, r := range runsList {
		runs.Add(r.session, r.todo, "mac", "")
	}
	checkCardTodos := func(tb rapidFITB, cards []proto.Interaction, runs spacework.Runs) {
		tb.Helper()
		got := CardTodos(cards, func(sessions map[string]bool) spacework.Runs {
			// Return a Runs holding only the requested sessions' runs.
			out := spacework.Runs{}
			for _, r := range runsList {
				if sessions[r.session] {
					out.Add(r.session, r.todo, "mac", "")
				}
			}
			return out
		})
		wantSet := map[string]bool{}
		for _, ix := range cards {
			if id := ix.TodoID.String(); id != "" {
				wantSet[id] = true
			}
			if id := ix.Titles.SessionTodo.String(); id != "" {
				wantSet[id] = true
			}
			for _, r := range runsList {
				if r.session == ix.SessionID && ix.SessionID != "" && r.todo != "" {
					wantSet[r.todo] = true
				}
			}
			for _, id := range ix.InputTodos() {
				if id.String() != "" {
					wantSet[id.String()] = true
				}
			}
		}
		var want []string
		for id := range wantSet {
			want = append(want, id)
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			tb.Fatalf("CardTodos = %v, want %v", got, want)
		}
		if len(got) == 0 {
			hits.hit("card_todos_empty")
		} else {
			hits.hit("card_todos_nonempty")
		}
		told := TellCards(cards)
		if len(told.Interactions) != len(cards) || len(told.Titles) != len(cards) {
			tb.Fatalf("TellCards sizes = %d/%d, want %d/%d", len(told.Interactions), len(told.Titles), len(cards), len(cards))
		}
		for i, ix := range cards {
			if told.Interactions[i].ID != ix.ID {
				tb.Fatalf("TellCards interaction %d = %q, want %q", i, told.Interactions[i].ID, ix.ID)
			}
			if told.Titles[wireids.InteractionID(ix.ID)] != ix.Titles {
				tb.Fatalf("TellCards titles[%q] = %+v, want %+v", ix.ID, told.Titles[wireids.InteractionID(ix.ID)], ix.Titles)
			}
		}
		hits.hit("tell_cards")
	}
	cards := []proto.Interaction{
		{ID: "a", SessionID: "s1", TodoID: "own", ToolInput: json.RawMessage(`{"todo_id":"todo_asked"}`)},
		{ID: "b", SessionID: "s3", Titles: proto.CardTitles{SessionTodo: "deleted"}},
		{ID: "c"},
	}
	checkCardTodos(t, cards, runs)
	checkCardTodos(t, nil, runs)
	checkCardTodos(t, []proto.Interaction{{ID: "x", TodoID: "own", SessionID: "s2"}}, runs)

	// FileCards oracle.
	type placement struct {
		underMachine, under, as, side string
		via                           []string
	}
	canonical := func(m string) string { return strings.ToLower(m) }
	checkFileCards := func(tb rapidFITB, snap []proto.Interaction, want map[string]map[string]bool,
		places map[[2]string]placement) {
		tb.Helper()
		place := func(machine, sid string) (string, string, string, string, []string) {
			p, ok := places[[2]string{machine, sid}]
			if !ok {
				return "", "", "", "", nil
			}
			return p.underMachine, p.under, p.as, p.side, p.via
		}
		before := rapidFICloneInteractions(snap)
		got := FileCards(snap, want, canonical, place)
		// Independent oracle.
		canonWant := map[string]map[string]bool{}
		for m, ids := range want {
			cm := canonical(m)
			if canonWant[cm] == nil {
				canonWant[cm] = map[string]bool{}
			}
			for sid, ok := range ids {
				if ok {
					canonWant[cm][sid] = true
				}
			}
		}
		oracleOut := map[[2]string][]proto.Interaction{}
		seen := map[[2]string]map[string]bool{}
		file := func(m, sid string, ix proto.Interaction) {
			if !canonWant[m][sid] {
				return
			}
			k := [2]string{m, sid}
			if seen[k] == nil {
				seen[k] = map[string]bool{}
			}
			if ix.ID != "" && seen[k][ix.ID] {
				return
			}
			if ix.ID != "" {
				seen[k][ix.ID] = true
			}
			oracleOut[k] = append(oracleOut[k], ix)
		}
		for _, ix := range snap {
			mid := canonical(ix.MachineID)
			ix.MachineID = mid
			underMachine, under, as, side, via := place(mid, ix.SessionID)
			if ix.FoldedUnder == "" && under != "" {
				ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = under, as, side
				if underMachine != "" {
					ix.FoldedUnderMachineID = canonical(underMachine)
				}
			} else if ix.FoldedUnderMachineID != "" {
				ix.FoldedUnderMachineID = canonical(ix.FoldedUnderMachineID)
			}
			file(mid, ix.SessionID, ix)
			if ix.FoldedUnder != "" {
				file(cmp.Or(ix.FoldedUnderMachineID, mid), ix.FoldedUnder, ix)
			}
			if ix.FoldedSide != "" {
				file(mid, ix.FoldedSide, ix)
			}
			if under == "" || ix.FoldedUnder != under {
				continue
			}
			for _, row := range via {
				c := ix
				c.FoldedUnder, c.FoldedUnderMachineID, c.FoldedAs = row, "", ""
				file(mid, row, c)
			}
		}
		if len(got) != len(oracleOut) {
			tb.Fatalf("FileCards keys = %d, want %d (%v vs %v)", len(got), len(oracleOut), got, oracleOut)
		}
		for k, wantList := range oracleOut {
			gotList := got[k]
			if len(gotList) != len(wantList) {
				tb.Fatalf("FileCards[%v] len = %d, want %d", k, len(gotList), len(wantList))
			}
			for i := range wantList {
				if !reflect.DeepEqual(gotList[i], wantList[i]) {
					tb.Fatalf("FileCards[%v][%d] = %+v, want %+v", k, i, gotList[i], wantList[i])
				}
			}
			hits.hit("file_cards_key")
		}
		if len(got) == 0 {
			hits.hit("file_cards_empty")
		}
		// Input snapshot must not be mutated.
		if !reflect.DeepEqual(snap, before) {
			tb.Fatalf("FileCards mutated its input snapshot: before=%+v after=%+v", before, snap)
		}
	}
	// Deterministic witness: nested fold with via rows, folded-under and side copies.
	witnessSnap := []proto.Interaction{
		{ID: "ix1", MachineID: "MAC", SessionID: "s-sub", Delegating: true},
		{ID: "ix1", MachineID: "MAC", SessionID: "s-sub", Delegating: true},
		{ID: "ix2", MachineID: "mac", SessionID: "s-root", FoldedUnder: "s-parent", FoldedUnderMachineID: "PC", FoldedAs: "side", FoldedSide: "s-side"},
		{ID: "", MachineID: "mac", SessionID: "s-root"},
		{ID: "ix3", MachineID: "mac", SessionID: "s-other", FoldedUnder: "s-root", FoldedUnderMachineID: "pc"},
	}
	witnessWant := map[string]map[string]bool{"MAC": {"s-sub": true, "s-root": true, "s-parent": true, "s-agent": true, "s-side": true}, "pc": {"s-root": true}}
	witnessPlaces := map[[2]string]placement{
		{"mac", "s-sub"}:  {underMachine: "pc", under: "s-root", via: []string{"s-agent"}},
		{"mac", "s-root"}: {under: "s-root"},
	}
	checkFileCards(t, witnessSnap, witnessWant, witnessPlaces)
	checkFileCards(t, nil, witnessWant, witnessPlaces)
	checkFileCards(t, witnessSnap, nil, witnessPlaces)

	rapid.Check(t, func(rt *rapid.T) {
		// CardsOn and CardTodos randomized.
		n := rapid.IntRange(0, 4).Draw(rt, "nPending")
		pending := map[string]pendingCard{}
		for i := range n {
			m := []string{"mac", "pc"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("pendingMachine%d", i))]
			id := fmt.Sprintf("p%d", i)
			pending[id] = pendingCard{machine: m, ix: proto.Interaction{ID: id, MachineID: m}}
		}
		checkCardsOn(rt, []string{"mac", "pc"}[rapid.IntRange(0, 1).Draw(rt, "cardsOnMachine")], pending)

		nCards := rapid.IntRange(0, 4).Draw(rt, "nCards")
		var cards []proto.Interaction
		for i := range nCards {
			ix := proto.Interaction{ID: fmt.Sprintf("ix%d", i)}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cardSession%d", i)) {
				ix.SessionID = []string{"s1", "s2", "s3"}[rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cardSessionVal%d", i))]
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cardTodo%d", i)) {
				ix.TodoID = wireids.TodoID([]string{"own", "now", "other"}[rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cardTodoVal%d", i))])
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cardSessionTodo%d", i)) {
				ix.Titles.SessionTodo = wireids.TodoID([]string{"deleted", "before"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("cardSessionTodoVal%d", i))])
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cardInput%d", i)) {
				ix.ToolInput = json.RawMessage(fmt.Sprintf(`{"todo_id":"todo_%d"}`, rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cardInputVal%d", i))))
			}
			cards = append(cards, ix)
		}
		checkCardTodos(rt, cards, runs)

		// FileCards randomized.
		machines := []string{"mac", "pc"}
		ids := []string{"s0", "s1", "s2", "s3"}
		nSnap := rapid.IntRange(0, 5).Draw(rt, "nSnap")
		snap := make([]proto.Interaction, 0, nSnap)
		places := map[[2]string]placement{}
		want := map[string]map[string]bool{}
		for i := range nSnap {
			m := machines[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("snapMachine%d", i))]
			if rapid.Bool().Draw(rt, fmt.Sprintf("snapUpper%d", i)) {
				m = strings.ToUpper(m)
			}
			sid := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("snapSid%d", i))]
			ix := proto.Interaction{ID: fmt.Sprintf("sx%d", i), MachineID: m, SessionID: sid}
			if rapid.Bool().Draw(rt, fmt.Sprintf("snapNoID%d", i)) {
				ix.ID = ""
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("snapDelegating%d", i)) {
				ix.Delegating = true
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("snapFolded%d", i)) {
				ix.FoldedUnder = ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("snapFoldedVal%d", i))]
				if rapid.Bool().Draw(rt, fmt.Sprintf("snapFoldedMachine%d", i)) {
					ix.FoldedUnderMachineID = machines[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("snapFoldedMachineVal%d", i))]
				}
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("snapSide%d", i)) {
				ix.FoldedSide = ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("snapSideVal%d", i))]
			}
			snap = append(snap, ix)
			cm := canonical(m)
			if want[cm] == nil {
				want[cm] = map[string]bool{}
			}
			for _, other := range ids {
				if rapid.Bool().Draw(rt, fmt.Sprintf("want%d_%s", i, other)) {
					want[cm][other] = true
				}
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("wantOtherMachine%d", i)) {
				om := machines[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("wantOtherMachineVal%d", i))]
				if want[om] == nil {
					want[om] = map[string]bool{}
				}
				want[om][ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("wantOtherSid%d", i))]] = true
			}
		}
		for _, m := range machines {
			for _, sid := range ids {
				if rapid.Bool().Draw(rt, fmt.Sprintf("place%s%s", m, sid)) {
					p := placement{under: ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("placeUnder%s%s", m, sid))]}
					if rapid.Bool().Draw(rt, fmt.Sprintf("placeUnderMachine%s%s", m, sid)) {
						p.underMachine = machines[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("placeUnderMachineVal%s%s", m, sid))]
					}
					if rapid.Bool().Draw(rt, fmt.Sprintf("placeAs%s%s", m, sid)) {
						p.as = []string{proto.FoldedAsSide, proto.FoldedAsWorker}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("placeAsVal%s%s", m, sid))]
					}
					if rapid.Bool().Draw(rt, fmt.Sprintf("placeSide%s%s", m, sid)) {
						p.side = ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("placeSideVal%s%s", m, sid))]
					}
					if rapid.Bool().Draw(rt, fmt.Sprintf("placeVia%s%s", m, sid)) {
						p.via = []string{ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("placeVia1%s%s", m, sid))], ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("placeVia2%s%s", m, sid))]}
					}
					places[[2]string{m, sid}] = p
				}
			}
		}
		checkFileCards(rt, snap, want, places)
	})
	hits.require(t, "cards_on_empty", "cards_on_nonempty", "card_todos_empty", "card_todos_nonempty", "tell_cards",
		"file_cards_key", "file_cards_empty")
}
