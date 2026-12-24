package turnrecovery

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestWorkTurn1SessionPrecheck(t *testing.T) {
	base := proto.Session{
		SessionID:     "w1",
		Status:        proto.StatusDone,
		Launcher:      "gateway-a",
		Agent:         "claude",
		TurnError:     "API Error: 503 no eligible upstream account is currently available",
		TurnErrorKind: proto.TurnErrorTransient,
		TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
	}
	if !WorkTurn1SessionPrecheck(base, "no_account", base.TurnError, false, false) {
		t.Fatal("expected clean Turn-1 503 no_account work session to pass precheck")
	}
	over := base
	over.TurnError = "API Error: 529 overloaded_error"
	if !WorkTurn1SessionPrecheck(over, "overloaded", over.TurnError, false, false) {
		t.Fatal("expected clean Turn-1 529 overloaded work session to pass precheck")
	}
	// Error echo in LastText must not falsely block precheck.
	withEcho := base
	withEcho.LastText = base.TurnError
	if !WorkTurn1SessionPrecheck(withEcho, "no_account", base.TurnError, false, false) {
		t.Fatal("error echo in LastText should not block precheck")
	}

	reset := time.Now().Add(time.Hour)
	cases := []struct {
		name     string
		upClass  string
		reviewer bool
		meeting  bool
		mutate   func(*proto.Session)
		errText  string
	}{
		{"429 rate_limit excluded", "rate_limit", false, false, nil, ""},
		{"empty class excluded", "", false, false, nil, ""},
		{"assistant excluded", "no_account", false, false, func(s *proto.Session) { s.Assistant = true }, ""},
		{"subagent session excluded", "no_account", false, false, func(s *proto.Session) { s.IsSubagent = true }, ""},
		{"archived session excluded", "no_account", false, false, func(s *proto.Session) { s.Archived = true }, ""},
		{"user stop cause excluded", "no_account", false, false, func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopUser}
		}, ""},
		{"exit stop cause excluded", "no_account", false, false, func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopExit}
		}, ""},
		{"unknown future stop cause excluded", "no_account", false, false, func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopCause("future_stop")}
		}, ""},
		{"after work excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorAfterWork = true }, ""},
		{"reviewer excluded", "no_account", true, false, nil, ""},
		{"meeting excluded", "no_account", false, true, nil, ""},
		{"working excluded", "no_account", false, false, func(s *proto.Session) { s.Status = proto.StatusWorking }, ""},
		{"subagents excluded", "no_account", false, false, func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "sub1"}} }, ""},
		{"background excluded", "no_account", false, false, func(s *proto.Session) { s.Background = []proto.BackgroundTask{{ID: "bg1"}} }, ""},
		{"workflows excluded", "no_account", false, false, func(s *proto.Session) { s.Workflows = []proto.Workflow{{}} }, ""},
		{"pending interaction excluded", "no_account", false, false, func(s *proto.Session) { s.PendingInteractions = 1 }, ""},
		{"readonly reason excluded", "no_account", false, false, func(s *proto.Session) { s.ReadOnlyReason = "archived" }, ""},
		{"usage limit kind excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorUsageLimit }, ""},
		{"user kind excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorUser }, ""},
		{"unrecoverable kind excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorUnrecoverable }, ""},
		{"stopped kind excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorStopped }, ""},
		{"silent kind excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorNoOutput }, ""},
		{"invalid_argument code excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorCode = proto.TurnErrorUpstreamInvalidArgument }, ""},
		{"unlisted turn error code excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorCode = "other_error_code" }, ""},
		{"resets_at excluded", "no_account", false, false, func(s *proto.Session) { s.TurnErrorResetsAt = &reset }, ""},
		{"substantive LastText excluded", "no_account", false, false, func(s *proto.Session) { s.LastText = "I started looking at main.go and found the issue." }, ""},
		{"short real answer LastText excluded", "no_account", false, false, func(s *proto.Session) { s.LastText = "no" }, ""},
		{"prose starting with 503 LastText excluded", "no_account", false, false, func(s *proto.Session) { s.LastText = "503 no_account occurs when the gateway account pool is empty." }, ""},
		{"local network failure excluded", "no_account", false, false, nil, "dial tcp: lookup api.example.com: no such host"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			if tc.mutate != nil {
				tc.mutate(&s)
			}
			errText := tc.errText
			if errText == "" {
				errText = s.TurnError
			}
			if WorkTurn1SessionPrecheck(s, tc.upClass, errText, tc.reviewer, tc.meeting) {
				t.Fatalf("expected precheck=false for %s", tc.name)
			}
		})
	}
}

func TestIsWorkTurn1ErrorEcho(t *testing.T) {
	const err503 = "API Error: 503 no eligible upstream account is currently available"
	positives := []struct {
		name string
		text string
		err  string
	}{
		{"exact match", err503, err503},
		{"clipped session error ellipsis", err503, "API Error: 503 no eligible upstream…"},
		{"clipped text ellipsis", "API Error: 503 no eligible upstream...", err503},
		{"cutoff API Error marker", "API Error: 529 overloaded_error", ""},
		{"strict JSON error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, ""},
	}
	for _, tc := range positives {
		if !IsWorkTurn1ErrorEcho(tc.text, tc.err) {
			t.Fatalf("%s: expected IsWorkTurn1ErrorEcho=true for %q", tc.name, tc.text)
		}
	}
	negatives := []struct {
		name string
		text string
		err  string
	}{
		{"short answer no", "no", err503},
		{"short answer 503", "503", err503},
		{"short answer available", "available", err503},
		{"single paragraph Overloaded prose", "Overloaded upstream workers caused the 529 errors during the spike.", "API Error: 529 overloaded_error"},
		{"single paragraph 503 prose", "503 no_account occurs when all pool credentials are cooling.", err503},
		{"single paragraph Error prose", "Error: the 503 no_account branch is missing a fallback test.", err503},
		{"malformed JSON prefix with prose", `{"error": not json overloaded_error}`, ""},
	}
	for _, tc := range negatives {
		if IsWorkTurn1ErrorEcho(tc.text, tc.err) {
			t.Fatalf("%s: expected IsWorkTurn1ErrorEcho=false for %q", tc.name, tc.text)
		}
	}
}

func TestVerifyWorkTurn1ZeroProgress(t *testing.T) {
	const err503 = "API Error: 503 no eligible upstream account is currently available"

	t.Run("valid turn 1 with thinking and error echo", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix the failing unit test in pkg/foo"},
			{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "Checking..."},
			{ID: "e1", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: err503},
		}
		prompt, clipped, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, err503)
		if !ok || clipped || prompt != "Fix the failing unit test in pkg/foo" {
			t.Fatalf("got (%q, clipped=%v, ok=%v), want prompt and ok=true", prompt, clipped, ok)
		}
	})

	t.Run("empty transcript fails closed", func(t *testing.T) {
		if _, _, ok := VerifyWorkTurn1ZeroProgress(nil, false, err503, ""); ok {
			t.Fatal("empty transcript must fail closed")
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress([]proto.Item{}, false, err503, ""); ok {
			t.Fatal("zero-length transcript must fail closed")
		}
	})

	t.Run("transcript without user turn fails closed", func(t *testing.T) {
		items := []proto.Item{
			{ID: "e1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: err503, IsError: true},
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, err503); ok {
			t.Fatal("transcript with 0 user turns must fail closed")
		}
	})

	t.Run("clipped turn 1 user prompt flags promptClipped and clears userPrompt", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Long prompt...[truncated]", FullSize: 4096},
		}
		prompt, clipped, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, "")
		if !ok || !clipped || prompt != "" {
			t.Fatalf("got (%q, clipped=%v, ok=%v), want (\"\", true, true)", prompt, clipped, ok)
		}
	})

	t.Run("rejects has_more", func(t *testing.T) {
		items := []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix bug"}}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, true, err503, ""); ok {
			t.Fatal("has_more=true must fail closed")
		}
	})

	t.Run("rejects turn 2+", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Turn 1"},
			{ID: "u2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Turn 2"},
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, ""); ok {
			t.Fatal("Turn 2+ must fail closed")
		}
	})

	t.Run("rejects tool_use", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Turn 1"},
			{ID: "tu1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash"},
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, ""); ok {
			t.Fatal("KindToolUse must fail closed")
		}
	})

	t.Run("rejects tool_result", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Turn 1"},
			{ID: "tr1", Seq: 2, Role: "user", Kind: proto.KindToolResult},
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, ""); ok {
			t.Fatal("KindToolResult must fail closed")
		}
	})

	t.Run("rejects image", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Turn 1"},
			{ID: "img1", Seq: 2, Role: "assistant", Kind: proto.KindImage},
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, ""); ok {
			t.Fatal("KindImage must fail closed")
		}
	})

	t.Run("rejects substantive assistant prose even starting with Overloaded or 503", func(t *testing.T) {
		for _, reply := range []string{
			"I checked the gateway logs and saw 503 no_account on upstream A.",
			"Overloaded upstream workers caused the 529 errors during the spike.",
			"503 no_account occurs when the upstream pool is empty.",
			"no",
		} {
			items := []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Diagnose gateway"},
				{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: reply},
			}
			if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, ""); ok {
				t.Fatalf("substantive assistant reply %q must fail closed", reply)
			}
		}
	})

	t.Run("rejects user stop notice", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Turn 1"},
			{ID: "n1", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
		}
		if _, _, ok := VerifyWorkTurn1ZeroProgress(items, false, err503, ""); ok {
			t.Fatal("InterruptedNotice must fail closed")
		}
	})
}

func TestWorkTurn1ExplicitlyLocked(t *testing.T) {
	tierResolved := &assistantwire.ResolvedLaunchWire{
		Preset: "claude-opus",
		Sources: assistantwire.LaunchSourcesWire{
			Runtime: "preset", Channel: "preset", Model: "preset",
		},
	}
	if WorkTurn1ExplicitlyLocked(tierResolved, "claude-opus", "", "", "", "", false, "", "", "", "", nil) {
		t.Fatal("tier preset launch must allow failover")
	}
	explicitModel := &assistantwire.ResolvedLaunchWire{
		Preset: "claude-opus",
		Sources: assistantwire.LaunchSourcesWire{
			Runtime: "preset", Channel: "preset", Model: "explicit",
		},
	}
	if !WorkTurn1ExplicitlyLocked(explicitModel, "claude-opus", "", "claude-opus-5-5", "", "", false, "", "", "", "", nil) {
		t.Fatal("explicit model must forbid failover")
	}
	explicitChannelWithTier := &assistantwire.ResolvedLaunchWire{
		Preset: "claude-opus",
		Sources: assistantwire.LaunchSourcesWire{
			Runtime: "preset", Channel: "explicit", Model: "preset",
		},
	}
	if !WorkTurn1ExplicitlyLocked(explicitChannelWithTier, "claude-opus", "", "", "", "gateway-a", false, "", "", "", "", nil) {
		t.Fatal("explicit channel combined with tier preset must forbid failover")
	}
	explicitRuntimeWithTier := &assistantwire.ResolvedLaunchWire{
		Preset: "claude-opus",
		Sources: assistantwire.LaunchSourcesWire{
			Runtime: "explicit", Channel: "preset", Model: "preset",
		},
	}
	if !WorkTurn1ExplicitlyLocked(explicitRuntimeWithTier, "claude-opus", "", "", "claude", "", false, "", "", "", "", nil) {
		t.Fatal("explicit runtime combined with tier preset must forbid failover")
	}
	if !WorkTurn1ExplicitlyLocked(nil, "claude-opus", "", "", "", "gateway-a", false, "", "", "", "", nil) {
		t.Fatal("raw channel combined with tier preset (nil resolved) must forbid failover")
	}
	explicitChannel := &assistantwire.ResolvedLaunchWire{
		Preset: "",
		Sources: assistantwire.LaunchSourcesWire{
			Runtime: "launcher_default", Channel: "explicit", Model: "launcher_default",
		},
	}
	if !WorkTurn1ExplicitlyLocked(explicitChannel, "", "gateway-a", "", "", "", false, "", "", "", "", nil) {
		t.Fatal("explicit channel without preset must forbid failover")
	}
	if !WorkTurn1ExplicitlyLocked(tierResolved, "claude-opus", "", "", "", "", false, "gateway-a", "", "", "", nil) {
		t.Fatal("explicit model_pick must forbid failover")
	}
	if !WorkTurn1ExplicitlyLocked(tierResolved, "claude-opus", "", "", "", "", false, "", "", "", "", &proto.ModelPick{Model: "claude-opus-5-5"}) {
		t.Fatal("session ModelPick must forbid failover")
	}
}

func TestWorkTurn1SwitchNoticeLocales(t *testing.T) {
	for _, lang := range i18n.Langs {
		msg := WorkTurn1SwitchNotice(lang, "gateway-a", "claude-opus-5-5", "gateway-b", "gpt-5", "no_account")
		if !strings.Contains(msg, "gateway-a/claude-opus-5-5") || !strings.Contains(msg, "gateway-b/gpt-5") {
			t.Fatalf("lang=%s unexpected switch notice: %q", lang, msg)
		}
		msg529 := WorkTurn1SwitchNotice(lang, "gateway-a", "", "gateway-b", "", "overloaded")
		if !strings.Contains(msg529, "gateway-a") || !strings.Contains(msg529, "gateway-b") || !strings.Contains(msg529, "529") {
			t.Fatalf("lang=%s unexpected 529 switch notice: %q", lang, msg529)
		}
	}
}
