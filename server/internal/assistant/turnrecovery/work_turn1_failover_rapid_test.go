package turnrecovery

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

// The rapid properties below use clean-base + bounded fault-injection generators so every trial
// exercises both positive passes and isolated single-predicate failures rather than suffering from
// independent-draw sparsity.

const (
	rapidErr503 = "API Error: 503 no eligible upstream account is currently available"
	rapidErr529 = "API Error: 529 overloaded_error"
)

func drawCleanWorkTurn1Session(t *rapid.T) (s proto.Session, upClass, errText string) {
	upClass = rapid.SampledFrom([]string{"no_account", "overloaded"}).Draw(t, "upClass")
	baseErr := rapidErr503
	if upClass == "overloaded" {
		baseErr = rapidErr529
	}
	errPlacement := rapid.IntRange(0, 2).Draw(t, "errPlacement")
	var sessErr string
	switch errPlacement {
	case 0:
		sessErr, errText = baseErr, baseErr
	case 1:
		sessErr, errText = baseErr, ""
	case 2:
		sessErr, errText = "", baseErr
	}
	clippedEllipsis := baseErr[:24] + "…"
	clippedDots := baseErr[:24] + "..."
	lastText := rapid.SampledFrom([]string{
		"",
		baseErr,
		clippedEllipsis,
		clippedDots,
		`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		`{"error":{"code":"no_account","message":"503 no eligible upstream account"}}`,
	}).Draw(t, "cleanLastText")

	s = proto.Session{
		SessionID:     "w-clean",
		Status:        rapid.SampledFrom([]string{proto.StatusDone, proto.StatusIdle}).Draw(t, "status"),
		TurnError:     sessErr,
		TurnErrorKind: rapid.SampledFrom([]string{"", proto.TurnErrorTransient}).Draw(t, "errKind"),
		TurnErrorCode: rapid.SampledFrom([]string{"", proto.TurnErrorUpstreamUnavailable}).Draw(t, "errCode"),
		LastText:      lastText,
	}
	if rapid.Bool().Draw(t, "hasCaps") {
		s.Capabilities = &proto.SessionCapabilities{
			StopCause: rapid.SampledFrom([]proto.StopCause{
				proto.StopUnknown,
				proto.StopTransientError,
				proto.StopIdle,
				proto.StopRestart,
			}).Draw(t, "cleanStopCause"),
		}
	}
	switch rapid.IntRange(0, 2).Draw(t, "cleanUndelivered") {
	case 1:
		empty := []proto.UndeliveredMessage{}
		s.Undelivered = &empty
	case 2:
		expired := []proto.UndeliveredMessage{{
			ID:     "u-exp",
			State:  proto.UndeliveredFailed,
			Reason: proto.UndeliveredReceiptExpired,
		}}
		s.Undelivered = &expired
	}
	return s, upClass, errText
}

// TestRapidWorkTurn1SessionPrecheckInvariants verifies every individual predicate and combined
// failure mode of WorkTurn1SessionPrecheck using clean-base + 0..4 fault injection.
func TestRapidWorkTurn1SessionPrecheckInvariants(t *testing.T) {
	resetAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	const totalFaultKinds = 26

	var passCount, singleFaultCount, multiFaultCount int

	rapid.Check(t, func(t *rapid.T) {
		s, upClass, errText := drawCleanWorkTurn1Session(t)
		isReviewer := false
		isMeeting := false

		// ~30% clean passes, ~50% isolated single-predicate faults, ~20% multi-fault combinations.
		var faultN int
		mode := rapid.IntRange(0, 9).Draw(t, "faultMode")
		switch {
		case mode <= 2:
			faultN = 0
		case mode <= 7:
			faultN = 1
		default:
			faultN = rapid.IntRange(2, 4).Draw(t, "multiFaultN")
		}

		applied := make([]int, 0, faultN)
		for i := 0; i < faultN; i++ {
			f := rapid.IntRange(0, totalFaultKinds-1).Draw(t, "faultKind")
			applied = append(applied, f)
			switch f {
			case 0:
				upClass = rapid.SampledFrom([]string{"", "rate_limit", "other"}).Draw(t, "badUpClass")
			case 1:
				s.Assistant = true
			case 2:
				s.IsSubagent = true
			case 3:
				s.Archived = true
			case 4:
				s.TurnErrorAfterWork = true
			case 5:
				isReviewer = true
			case 6:
				isMeeting = true
			case 7:
				s.Capabilities = &proto.SessionCapabilities{
					StopCause: rapid.SampledFrom([]proto.StopCause{
						proto.StopUser,
						proto.StopExit,
						proto.StopCause("future_stop"),
					}).Draw(t, "badStopCause"),
				}
			case 8:
				s.Status = rapid.SampledFrom([]string{"", proto.StatusWorking, proto.StatusOffline, proto.StatusInterrupted, "unknown"}).Draw(t, "badStatus")
			case 9:
				s.Starting = true
			case 10:
				n := rapid.IntRange(1, 3).Draw(t, "queuedN")
				s.Queued = make([]string, n)
				for j := range s.Queued {
					s.Queued[j] = "queued msg"
				}
				s.QueuedRelayed = uint16(rapid.IntRange(0, n).Draw(t, "queuedRelayed"))
			case 11:
				s.QueuedRelayed = uint16(rapid.IntRange(1, 3).Draw(t, "relayedOnly"))
			case 12:
				var msg proto.UndeliveredMessage
				switch rapid.IntRange(0, 2).Draw(t, "pendingUndeliveredKind") {
				case 0:
					msg = proto.UndeliveredMessage{ID: "u-held-wait", State: proto.UndeliveredWaiting}
				case 1:
					msg = proto.UndeliveredMessage{ID: "u-held-fail", State: proto.UndeliveredFailed}
				case 2:
					msg = proto.UndeliveredMessage{ID: "u-log-wait", State: proto.UndeliveredWaiting, Reason: proto.UndeliveredQueued}
				}
				list := []proto.UndeliveredMessage{msg}
				s.Undelivered = &list
			case 13:
				s.PendingInteractions = rapid.IntRange(1, 3).Draw(t, "pendingIx")
			case 14:
				s.ReadOnlyReason = rapid.SampledFrom([]string{"archived", "read-only"}).Draw(t, "roReason")
			case 15:
				s.SetHiddenByDirectory(true)
			case 16:
				s.SetDeleted(true)
			case 17:
				s.Subagents = []proto.Subagent{{ID: "sub1"}}
			case 18:
				s.Background = []proto.BackgroundTask{{ID: "bg1"}}
			case 19:
				s.Workflows = []proto.Workflow{{}}
			case 20:
				s.Loop = &proto.LoopInfo{}
			case 21:
				if rapid.Bool().Draw(t, "resetOrResumes") {
					s.TurnErrorResetsAt = &resetAt
				} else {
					s.TurnErrorResumes = true
				}
			case 22:
				s.TurnErrorKind = rapid.SampledFrom([]string{
					proto.TurnErrorUsageLimit,
					proto.TurnErrorUser,
					proto.TurnErrorUnrecoverable,
					proto.TurnErrorStopped,
					proto.TurnErrorNoOutput,
				}).Draw(t, "badErrKind")
			case 23:
				s.TurnErrorCode = rapid.SampledFrom([]string{
					proto.TurnErrorRateLimited,
					proto.TurnErrorUpstreamInvalidArgument,
					proto.TurnErrorRuntimeStepDesync,
					"other_code",
				}).Draw(t, "badErrCode")
			case 24:
				badErr := rapid.SampledFrom([]string{
					"",
					"dial tcp: lookup api.example.com: no such host",
					"HTTP 400 invalid_request_error: bad schema",
					"This conversation was compacted natively by Claude Code and its compaction is sealed to that account",
				}).Draw(t, "badErrText")
				if badErr == "" {
					s.TurnError, errText = "", ""
				} else if rapid.Bool().Draw(t, "badInErrTextArg") {
					errText = badErr
				} else {
					errText = ""
					s.TurnError = badErr
				}
			case 25:
				s.LastText = rapid.SampledFrom([]string{
					"no",
					"503",
					"API Error...",
					"Overloaded upstream workers caused the 529 errors.",
					"503 no_account occurs when all upstream credentials cool down.",
					"I started checking main.go.",
				}).Draw(t, "badLastText")
			}
		}

		got := WorkTurn1SessionPrecheck(s, upClass, errText, isReviewer, isMeeting)
		want := faultN == 0
		if got != want {
			t.Fatalf("WorkTurn1SessionPrecheck = %v, want %v (faultN=%d applied=%v upClass=%q errText=%q sess=%+v)",
				got, want, faultN, applied, upClass, errText, s)
		}
		switch {
		case faultN == 0:
			passCount++
		case faultN == 1:
			singleFaultCount++
		default:
			multiFaultCount++
		}
	})

	if passCount == 0 || singleFaultCount == 0 || multiFaultCount == 0 {
		t.Fatalf("generator coverage sparse: pass=%d single=%d multi=%d (all must be > 0)", passCount, singleFaultCount, multiFaultCount)
	}
}

// TestRapidWorkTurn1ExplicitlyLockedInvariants verifies both the exact specification and
// behavioral monotonicity of WorkTurn1ExplicitlyLocked (adding any explicit source or pick
// never unlocks a locked configuration, and pure preset-sourced resolutions stay unlocked).
func TestRapidWorkTurn1ExplicitlyLockedInvariants(t *testing.T) {
	srcPool := []string{"", "preset", "explicit", "config_default", "launcher_default"}
	nonExplicitPool := []string{"", "preset", "config_default", "launcher_default"}
	optStr := func(t *rapid.T, label string, val string) string {
		if rapid.Bool().Draw(t, label) {
			return val
		}
		return ""
	}
	rapid.Check(t, func(t *rapid.T) {
		hasResolved := rapid.Bool().Draw(t, "hasResolved")
		var resolved *assistantwire.ResolvedLaunchWire
		if hasResolved {
			resolved = &assistantwire.ResolvedLaunchWire{
				Preset: optStr(t, "resPreset", "high"),
				Sources: assistantwire.LaunchSourcesWire{
					Model:   rapid.SampledFrom(srcPool).Draw(t, "srcModel"),
					Channel: rapid.SampledFrom(srcPool).Draw(t, "srcChannel"),
					Runtime: rapid.SampledFrom(srcPool).Draw(t, "srcRuntime"),
				},
			}
		}
		rawTier := optStr(t, "rawTier", "high")
		rawLauncher := optStr(t, "rawLauncher", "gateway-a")
		rawModel := optStr(t, "rawModel", "claude-opus-5-5")
		rawRuntime := optStr(t, "rawRuntime", "claude")
		rawChannel := optStr(t, "rawChannel", "gateway-a")
		defaulted := rapid.Bool().Draw(t, "defaulted")
		pickL := optStr(t, "pickL", "gateway-a")
		pickM := optStr(t, "pickM", "claude-opus-5-5")
		pickRt := optStr(t, "pickRt", "claude")
		pickCh := optStr(t, "pickCh", "gateway-a")
		var sessPick *proto.ModelPick
		if rapid.Bool().Draw(t, "hasSessPick") {
			sessPick = &proto.ModelPick{
				Launcher: optStr(t, "spL", "gateway-a"),
				Model:    optStr(t, "spM", "claude-opus-5-5"),
				Runtime:  optStr(t, "spRt", "claude"),
				Channel:  optStr(t, "spCh", "gateway-a"),
			}
		}

		got := WorkTurn1ExplicitlyLocked(resolved, rawTier, rawLauncher, rawModel, rawRuntime, rawChannel, defaulted, pickL, pickM, pickRt, pickCh, sessPick)

		hasPick := pickL != "" || pickM != "" || pickRt != "" || pickCh != ""
		hasSessPickVal := sessPick != nil && (sessPick.Launcher != "" || sessPick.Model != "" || sessPick.Runtime != "" || sessPick.Channel != "")
		var want bool
		switch {
		case hasPick || hasSessPickVal:
			want = true
		case resolved != nil:
			want = resolved.Sources.Model == "explicit" || resolved.Sources.Channel == "explicit" || resolved.Sources.Runtime == "explicit"
		default:
			want = rawModel != "" || rawRuntime != "" || rawChannel != "" || (rawTier == "" && !defaulted && rawLauncher != "")
		}
		if got != want {
			t.Fatalf("WorkTurn1ExplicitlyLocked = %v, want %v (resolved=%+v raw=%q/%q/%q/%q/%q defaulted=%v pick=%q/%q/%q/%q sessPick=%+v)",
				got, want, resolved, rawTier, rawLauncher, rawModel, rawRuntime, rawChannel, defaulted, pickL, pickM, pickRt, pickCh, sessPick)
		}

		// Behavioral monotonicity: adding any explicit source or pick to a locked state NEVER unlocks it,
		// and adding an explicit source/pick to any state ALWAYS locks it.
		if got {
			var resCopy *assistantwire.ResolvedLaunchWire
			if resolved != nil {
				cp := *resolved
				cp.Sources.Model = "explicit"
				resCopy = &cp
			}
			if !WorkTurn1ExplicitlyLocked(resCopy, rawTier, rawLauncher, rawModel, rawRuntime, rawChannel, defaulted, "gateway-a", pickM, pickRt, pickCh, sessPick) {
				t.Fatal("adding explicit lock flipped locked=true -> false")
			}
		}
		// Pure preset-derived resolution with no picks MUST always remain unlocked (even if raw fields are non-empty).
		presetRes := &assistantwire.ResolvedLaunchWire{
			Preset: "high",
			Sources: assistantwire.LaunchSourcesWire{
				Model:   rapid.SampledFrom(nonExplicitPool).Draw(t, "unlockSrcModel"),
				Channel: rapid.SampledFrom(nonExplicitPool).Draw(t, "unlockSrcChannel"),
				Runtime: rapid.SampledFrom(nonExplicitPool).Draw(t, "unlockSrcRuntime"),
			},
		}
		if WorkTurn1ExplicitlyLocked(presetRes, rawTier, rawLauncher, rawModel, rawRuntime, rawChannel, defaulted, "", "", "", "", nil) {
			t.Fatalf("pure non-explicit preset resolution unexpectedly locked: %+v", presetRes)
		}
		// Setting any single explicit source on a preset resolution MUST always lock it.
		lockedRes := *presetRes
		switch rapid.IntRange(0, 2).Draw(t, "explicitAxis") {
		case 0:
			lockedRes.Sources.Model = "explicit"
		case 1:
			lockedRes.Sources.Channel = "explicit"
		case 2:
			lockedRes.Sources.Runtime = "explicit"
		}
		if !WorkTurn1ExplicitlyLocked(&lockedRes, rawTier, rawLauncher, rawModel, rawRuntime, rawChannel, defaulted, "", "", "", "", nil) {
			t.Fatalf("explicit source on preset resolution failed to lock: %+v", lockedRes)
		}
	})
}

// TestRapidWorkTurn1ZeroProgressAndErrorEchoInvariants verifies every fail-closed transcript
// predicate and error-echo boundary via clean-base + 0..3 fault injection.
func TestRapidWorkTurn1ZeroProgressAndErrorEchoInvariants(t *testing.T) {
	const totalFaultKinds = 13

	var passCount, singleFaultCount, multiFaultCount int

	rapid.Check(t, func(t *rapid.T) {
		fullErr := rapid.SampledFrom([]string{rapidErr503, rapidErr529}).Draw(t, "fullErr")
		// Test both full sessionErr and clipped sessionErr (testing symmetric isClippedErrorPrefix).
		sessionErr := fullErr
		if rapid.Bool().Draw(t, "clippedSessionErr") {
			sessionErr = fullErr[:24] + "…"
		}
		clippedItemEcho := fullErr[:24] + rapid.SampledFrom([]string{"…", "..."}).Draw(t, "clipSuffix")
		sessionLastText := rapid.SampledFrom([]string{
			"",
			sessionErr,
			fullErr,
			clippedItemEcho,
			`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		}).Draw(t, "cleanSessionLastText")

		// Build a clean Turn-1 transcript with 1 user item and 0..3 benign items.
		userItem := proto.Item{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix the failing test"}
		wantPrompt := "Fix the failing test"
		wantClipped := false
		if rapid.Bool().Draw(t, "userClipped") {
			userItem.FullSize = rapid.IntRange(1024, 8192).Draw(t, "fullSize")
			wantClipped = true
			wantPrompt = ""
		}
		benignN := rapid.IntRange(0, 3).Draw(t, "benignN")
		items := make([]proto.Item, 0, benignN+2)
		userPos := rapid.IntRange(0, benignN).Draw(t, "userPos")
		for i := 0; i <= benignN; i++ {
			if i == userPos {
				items = append(items, userItem)
				continue
			}
			var it proto.Item
			switch rapid.IntRange(0, 7).Draw(t, "benignKind") {
			case 0:
				it = proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "planning"}
			case 1:
				it = proto.Item{Role: "system", Kind: proto.KindNotice, Text: "session started"}
			case 2:
				it = proto.Item{Role: "user", Kind: proto.KindText, Text: "old draft", Withdrawn: true}
			case 3:
				it = proto.Item{Role: "assistant", Kind: proto.KindText, Text: "   "}
			case 4:
				it = proto.Item{Role: "assistant", Kind: proto.KindText, Text: "backend error", IsError: true}
			case 5:
				it = proto.Item{Role: "assistant", Kind: proto.KindText, Text: fullErr}
			case 6:
				it = proto.Item{Role: "assistant", Kind: proto.KindText, Text: clippedItemEcho}
			case 7:
				it = proto.Item{Role: "assistant", Kind: proto.KindText, Text: `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}
			}
			items = append(items, it)
		}
		hasMore := false

		// ~30% clean passes, ~50% isolated single-predicate faults, ~20% multi-fault combinations.
		var faultN int
		mode := rapid.IntRange(0, 9).Draw(t, "faultMode")
		switch {
		case mode <= 2:
			faultN = 0
		case mode <= 7:
			faultN = 1
		default:
			faultN = rapid.IntRange(2, 3).Draw(t, "multiFaultN")
		}

		applied := make([]int, 0, faultN)
		for i := 0; i < faultN; i++ {
			f := rapid.IntRange(0, totalFaultKinds-1).Draw(t, "faultKind")
			applied = append(applied, f)
			switch f {
			case 0:
				hasMore = true
			case 1:
				items = nil
			case 2:
				// Remove all non-withdrawn user items so userTurns == 0 while len(items) > 0.
				filtered := make([]proto.Item, 0, len(items))
				for _, it := range items {
					if it.Kind == proto.KindText && it.Role == "user" && !it.Withdrawn {
						continue
					}
					filtered = append(filtered, it)
				}
				if len(filtered) == 0 {
					filtered = append(filtered, proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "thinking"})
				}
				items = filtered
			case 3:
				// Ensure at least 2 active user turns (if case 1/2 wiped user items, add 2).
				count := 0
				for _, it := range items {
					if it.Kind == proto.KindText && it.Role == "user" && !it.Withdrawn && it.ToolUseID == "" {
						count++
					}
				}
				for count < 2 {
					items = append(items, proto.Item{Role: "user", Kind: proto.KindText, Text: "Turn 2 follow-up"})
					count++
				}
			case 4:
				badKind := rapid.SampledFrom([]string{
					proto.KindToolUse,
					proto.KindToolResult,
					proto.KindImage,
					proto.KindFold,
					proto.KindVisualization,
					proto.KindRecap,
					"unknown_kind",
				}).Draw(t, "disallowedKind")
				items = append(items, proto.Item{Role: "assistant", Kind: badKind, Text: "x"})
			case 5:
				items = append(items, proto.Item{Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			case 6:
				items = append(items, proto.Item{Role: "user", Kind: proto.KindText, Text: "tool output", ToolUseID: "tu-1"})
			case 7:
				items = append(items, proto.Item{Role: "system", Kind: proto.KindNotice, Compact: &proto.Compact{}})
			case 8:
				items = append(items, proto.Item{Role: "assistant", Kind: proto.KindText, ModelRefusal: &proto.ModelRefusal{Subtype: "refused"}})
			case 9:
				items = append(items, proto.Item{Role: "user", Kind: proto.KindNotice, Wake: true})
			case 10:
				badText := rapid.SampledFrom([]string{
					"no",
					"503",
					"API Error...",
					"Overloaded upstream workers caused the 529 errors during the spike.",
					"503 no_account occurs when the upstream pool has no healthy credentials.",
					"I inspected the failing handler.",
				}).Draw(t, "substantiveAssistant")
				items = append(items, proto.Item{Role: "assistant", Kind: proto.KindText, Text: badText})
			case 11:
				items = append(items, proto.Item{Role: "system", Kind: proto.KindText, Text: "Substantive non-error system message"})
			case 12:
				sessionLastText = rapid.SampledFrom([]string{
					"no",
					"503",
					"API Error...",
					"Overloaded upstream workers caused the 529 errors.",
					"I checked main.go.",
				}).Draw(t, "badSessionLastText")
			}
		}

		prompt, clipped, ok := VerifyWorkTurn1ZeroProgress(items, hasMore, sessionErr, sessionLastText)
		wantOK := faultN == 0
		if ok != wantOK {
			t.Fatalf("VerifyWorkTurn1ZeroProgress = %v, want %v (faultN=%d applied=%v hasMore=%v lastText=%q items=%+v)",
				ok, wantOK, faultN, applied, hasMore, sessionLastText, items)
		}
		if wantOK {
			if clipped != wantClipped || prompt != wantPrompt {
				t.Fatalf("clean Turn-1 returned (prompt=%q, clipped=%v), want (%q, %v)", prompt, clipped, wantPrompt, wantClipped)
			}
			passCount++
		} else if faultN == 1 {
			singleFaultCount++
		} else {
			multiFaultCount++
		}
	})

	if passCount == 0 || singleFaultCount == 0 || multiFaultCount == 0 {
		t.Fatalf("transcript generator coverage sparse: pass=%d single=%d multi=%d (all must be > 0)", passCount, singleFaultCount, multiFaultCount)
	}

	// Independent property for IsWorkTurn1ErrorEcho: short real words, short ellipsis prefixes, and prose are NEVER echoes.
	rapid.Check(t, func(t *rapid.T) {
		word := rapid.SampledFrom([]string{"no", "503", "529", "available", "upstream", "error", "ok", "yes"}).Draw(t, "word")
		if IsWorkTurn1ErrorEcho(word, rapidErr503) || IsWorkTurn1ErrorEcho(word, rapidErr529) {
			t.Fatalf("short real answer %q misclassified as error echo", word)
		}
		prefix := rapid.SampledFrom([]string{"Overloaded ", "503 no_account ", "529 overloaded ", "Error: ", "Service unavailable "}).Draw(t, "prefix")
		body := rapid.StringMatching(`[a-z]{3,12}( [a-z]{3,10}){2,6}\.`).Draw(t, "body")
		prose := prefix + body
		if IsWorkTurn1ErrorEcho(prose, rapidErr503) || IsWorkTurn1ErrorEcho(prose, rapidErr529) {
			t.Fatalf("substantive engineering prose %q misclassified as error echo", prose)
		}
		// Clipped prefixes shorter than minWorkTurn1ClipPrefix must NOT match even when they prefix errText
		// (using a non-CutOff upstream error line so assistantwire.CutOff's "API Error:" prefix does not mask the threshold).
		const plainUpstreamErr = "503 no eligible upstream account is currently available"
		shortLen := rapid.IntRange(1, minWorkTurn1ClipPrefix-1).Draw(t, "shortClipLen")
		shortClip := plainUpstreamErr[:shortLen] + "…"
		if IsWorkTurn1ErrorEcho(shortClip, plainUpstreamErr) {
			t.Fatalf("too-short clipped prefix %q (len=%d) misclassified as error echo", shortClip, shortLen)
		}
	})
}

// TestWorkTurn1FailoverRegressions records minimized concrete regression examples discovered
// during adversarial and automated review (per server/REVIEW.md).
func TestWorkTurn1FailoverRegressions(t *testing.T) {
	clean := func() proto.Session {
		return proto.Session{
			SessionID:     "w1",
			Status:        proto.StatusDone,
			TurnError:     rapidErr503,
			TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
		}
	}

	t.Run("empty_status_fails_closed", func(t *testing.T) {
		s := clean()
		s.Status = ""
		if WorkTurn1SessionPrecheck(s, "no_account", rapidErr503, false, false) {
			t.Fatal("empty Status must fail closed")
		}
	})

	t.Run("owner_queued_input_blocks_precheck", func(t *testing.T) {
		s := clean()
		s.Queued = []string{"hold on, inspect pkg/a first"}
		if WorkTurn1SessionPrecheck(s, "no_account", rapidErr503, false, false) {
			t.Fatal("owner queued input must block precheck")
		}
		// Even relayed queued messages must not be dropped by stopping & replacing the session.
		s.QueuedRelayed = 1
		if WorkTurn1SessionPrecheck(s, "no_account", rapidErr503, false, false) {
			t.Fatal("relayed queued input must block Turn-1 replacement precheck")
		}
	})

	t.Run("pending_undelivered_owner_input_blocks_precheck", func(t *testing.T) {
		held := []proto.UndeliveredMessage{{ID: "m1", Text: "wait", State: proto.UndeliveredWaiting}}
		s := clean()
		s.Undelivered = &held
		if WorkTurn1SessionPrecheck(s, "no_account", rapidErr503, false, false) {
			t.Fatal("hub-held undelivered owner input must block precheck")
		}
		logicalWaiting := []proto.UndeliveredMessage{{ID: "m2", Text: "wait", State: proto.UndeliveredWaiting, Reason: proto.UndeliveredQueued}}
		s.Undelivered = &logicalWaiting
		if WorkTurn1SessionPrecheck(s, "no_account", rapidErr503, false, false) {
			t.Fatal("logical waiting undelivered owner input must block precheck")
		}
		// Already-expired logical receipt entry is not pending input and must not falsely block.
		expired := []proto.UndeliveredMessage{{ID: "m3", Text: "old", State: proto.UndeliveredFailed, Reason: proto.UndeliveredReceiptExpired}}
		s.Undelivered = &expired
		if !WorkTurn1SessionPrecheck(s, "no_account", rapidErr503, false, false) {
			t.Fatal("expired failed logical undelivered entry should not block precheck")
		}
	})

	t.Run("short_answer_substring_not_error_echo", func(t *testing.T) {
		for _, ans := range []string{"no", "503", "available"} {
			if IsWorkTurn1ErrorEcho(ans, rapidErr503) {
				t.Fatalf("short answer %q must not match error echo", ans)
			}
		}
	})

	t.Run("clipped_error_echo_prefix_threshold", func(t *testing.T) {
		if !IsWorkTurn1ErrorEcho(rapidErr503[:24]+"…", rapidErr503) {
			t.Fatal("24-char clipped error prefix must match error echo")
		}
		if IsWorkTurn1ErrorEcho("API Error...", rapidErr503) {
			t.Fatal("short clipped prefix (<16 chars) must not match error echo")
		}
	})

	t.Run("prose_starting_with_overloaded_or_503_not_error_echo", func(t *testing.T) {
		for _, prose := range []string{
			"Overloaded upstream workers caused the 529 errors during the spike.",
			"503 no_account occurs when all pool credentials are cooling.",
		} {
			if IsWorkTurn1ErrorEcho(prose, rapidErr503) {
				t.Fatalf("prose %q must not match error echo", prose)
			}
		}
	})

	t.Run("empty_transcript_fails_closed", func(t *testing.T) {
		if _, _, ok := VerifyWorkTurn1ZeroProgress(nil, false, rapidErr503, ""); ok {
			t.Fatal("empty transcript must fail closed")
		}
	})

	t.Run("tier_plus_explicit_channel_or_runtime_stays_locked", func(t *testing.T) {
		chLocked := &assistantwire.ResolvedLaunchWire{
			Preset:  "high",
			Sources: assistantwire.LaunchSourcesWire{Runtime: "preset", Channel: "explicit", Model: "preset"},
		}
		rtLocked := &assistantwire.ResolvedLaunchWire{
			Preset:  "high",
			Sources: assistantwire.LaunchSourcesWire{Runtime: "explicit", Channel: "preset", Model: "preset"},
		}
		if !WorkTurn1ExplicitlyLocked(chLocked, "high", "", "", "", "gateway-a", false, "", "", "", "", nil) {
			t.Fatal("tier + explicit channel must stay locked")
		}
		if !WorkTurn1ExplicitlyLocked(rtLocked, "high", "", "", "claude", "", false, "", "", "", "", nil) {
			t.Fatal("tier + explicit runtime must stay locked")
		}
	})
}
