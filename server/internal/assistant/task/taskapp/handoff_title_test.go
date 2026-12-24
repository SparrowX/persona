package taskapp

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"pgregory.net/rapid"
)

func TestHandoffTargetTitle(t *testing.T) {
	t.Run("main ignores session, shown, and candidate titles across locales", func(t *testing.T) {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			want := MainChatTitle(lang)
			if want == "" {
				t.Fatalf("MainChatTitle(%q) returned empty", lang)
			}
			for _, isTask := range []bool{false, true} {
				got := HandoffTargetTitle(true, isTask, want, "Linked task title", "stale physical auto title", "stale shown title")
				if got != want {
					t.Fatalf("lang=%s isTask=%v: got %q, want %q", lang, isTask, got, want)
				}
			}
		}
	})

	t.Run("main clips long titles and falls back when empty", func(t *testing.T) {
		longMain := strings.Repeat("a", 100)
		got := HandoffTargetTitle(true, false, longMain, "cand", "stale physical auto title", "stale shown title")
		wantClip := strings.Repeat("a", 80) + "…"
		if got != wantClip || strings.Contains(got, "stale") {
			t.Fatalf("long mainTitle not clipped safely: got %q, want %q", got, wantClip)
		}
		fallback := HandoffTargetTitle(true, true, "   ", "cand", "stale physical auto title", "stale shown title")
		if want := MainChatTitle(i18n.Default); fallback != want {
			t.Fatalf("empty mainTitle fallback = %q, want %q", fallback, want)
		}
	})

	t.Run("non-main leader and task keep exact precedence", func(t *testing.T) {
		cases := []struct {
			name                                      string
			isTask                                    bool
			candTitle, sessionTitle, shownTitle, want string
		}{
			{"leader prefers candTitle", false, "Release Ops", "Session Title", "Shown Title", "Release Ops"},
			{"leader falls back to sessionTitle", false, "  ", "Session Title", "Shown Title", "Session Title"},
			{"leader falls back to shownTitle", false, "", "", "Shown Title", "Shown Title"},
			{"task prefers sessionTitle", true, "Task Title", "Login fix chat", "Shown Title", "Login fix chat"},
			{"task falls back to shownTitle", true, "Task Title", "", "Shown Title", "Shown Title"},
			{"task falls back to candTitle", true, "Task Title", "", "", "Task Title"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := HandoffTargetTitle(false, tc.isTask, MainChatTitle(i18n.En), tc.candTitle, tc.sessionTitle, tc.shownTitle)
				if got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			})
		}
	})
}

func TestNormalizeHandoffSuggestionTargetTitleAndMainRefs(t *testing.T) {
	sameMachine := func(a, b string) bool {
		if a == "" || b == "" {
			return false
		}
		if a == "server-alias" {
			a = "server"
		}
		if b == "server-alias" {
			b = "server"
		}
		return a == b
	}

	logical := []db.LogicalConversation{
		{
			MachineID: "server",
			SessionID: "m1",
			Segments: []logwire.Segment{
				{MachineID: "server", SessionID: "m1-seg-retired", State: "retired"},
				{MachineID: "box-2", SessionID: "m1-seg-active", State: "active"},
			},
		},
		{
			MachineID: "server",
			SessionID: "m0-promoted",
			Segments: []logwire.Segment{
				{MachineID: "server", SessionID: "m0-promoted-seg", State: "active"},
			},
		},
		{
			MachineID: "server",
			SessionID: "lead-1",
			Segments: []logwire.Segment{
				{MachineID: "server", SessionID: "lead-1-seg-1", State: "active"},
			},
		},
	}

	activeLeaders := map[string]bool{"lead-1": true, "m0-promoted": true}
	isLeader := func(id string) bool { return activeLeaders[id] }
	former := [][2]string{
		{"server", "m0-former"},
		{"server", "m0-promoted"},
	}

	roots := MainHandoffRootRefs("server", "server", "m1", "server", "m1-rot", former, isLeader)
	refs := MainHandoffRefs("server", "server", "m1", "server", "m1-rot", former, isLeader, logical, sameMachine)

	t.Run("heals main, alias machine, logical segments, rotated and former mains", func(t *testing.T) {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			want := MainChatTitle(lang)
			for _, tc := range []struct {
				name, machine, session string
			}{
				{"current main", "server", "m1"},
				{"machine alias", "server-alias", "m1"},
				{"retired logical segment", "server", "m1-seg-retired"},
				{"cross-machine active segment", "box-2", "m1-seg-active"},
				{"rotated predecessor", "server", "m1-rot"},
				{"former main", "server", "m0-former"},
			} {
				got, changed := NormalizeHandoffSuggestionTargetTitle("handoff", tc.machine, tc.session, "stale physical auto title", lang, refs, sameMachine)
				if !changed || got != want {
					t.Fatalf("lang=%s %s: got (%q, %v), want (%q, true)", lang, tc.name, got, changed, want)
				}
				// Idempotent once already localized.
				again, changedAgain := NormalizeHandoffSuggestionTargetTitle("handoff", tc.machine, tc.session, got, lang, refs, sameMachine)
				if changedAgain || again != want {
					t.Fatalf("lang=%s %s idempotent: got (%q, %v), want (%q, false)", lang, tc.name, again, changedAgain, want)
				}
			}
		}
	})

	t.Run("leaves non-main, promoted former-main leaders, different machine, and non-handoff suggestions untouched", func(t *testing.T) {
		cases := []struct {
			name, kind, machine, session, title string
		}{
			{"leader", "handoff", "server", "lead-1", "Release Ops"},
			{"leader segment", "handoff", "server", "lead-1-seg-1", "Release Ops"},
			{"unarchived former main promoted to active leader", "handoff", "server", "m0-promoted", "Release Ops"},
			{"promoted former main logical segment", "handoff", "server", "m0-promoted-seg", "Release Ops"},
			{"task chat", "handoff", "server", "task-chat-1", "Login fix chat"},
			{"different machine same session id", "handoff", "other-box", "m1", "Other box main"},
			{"different machine rotated segment", "handoff", "other-box", "m1-seg-retired", "Other box seg"},
			{"empty machine", "handoff", "", "m1", "Unknown machine"},
			{"empty session", "handoff", "server", "", "Unknown session"},
			{"agent suggestion targeting main", "agent", "server", "m1", "Agent title"},
			{"reply suggestion", "reply", "server", "m1", "Reply title"},
			{"todo suggestion", "todo", "server", "m1", "Todo title"},
			{"conclusion suggestion", "conclusion", "server", "m1", "Conclusion title"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, changed := NormalizeHandoffSuggestionTargetTitle(tc.kind, tc.machine, tc.session, tc.title, i18n.En, refs, sameMachine)
				if changed || got != tc.title {
					t.Fatalf("got (%q, %v), want (%q, false)", got, changed, tc.title)
				}
			})
		}
	})

	t.Run("saved regression: legacy FormerMain empty machine falls back to defaultMachine not mainMachine", func(t *testing.T) {
		exact := func(a, b string) bool { return a != "" && a == b }
		movedRefs := MainHandoffRefs(
			"box-a", // cfg.MachineID
			"box-b", // cfg.mainRouteMachine() after main moved to box-b
			"m2",
			"", "",
			[][2]string{{"", "m0-legacy"}},
			nil,
			nil,
			exact,
		)
		gotA, changedA := NormalizeHandoffSuggestionTargetTitle("handoff", "box-a", "m0-legacy", "stale legacy", i18n.En, movedRefs, exact)
		if !changedA || gotA != MainChatTitle(i18n.En) {
			t.Fatalf("box-a legacy former main: got (%q, %v), want (%q, true)", gotA, changedA, MainChatTitle(i18n.En))
		}
		gotB, changedB := NormalizeHandoffSuggestionTargetTitle("handoff", "box-b", "m0-legacy", "Box B side chat", i18n.En, movedRefs, exact)
		if changedB || gotB != "Box B side chat" {
			t.Fatalf("box-b same session id must not false-match legacy box-a former main: got (%q, %v)", gotB, changedB)
		}
	})

	t.Run("saved regression: MainHandoffTitleState change detection and ReadLogicalIndex error preservation", func(t *testing.T) {
		var st MainHandoffTitleState
		title := "stale physical auto title"
		if st.NormalizeTitle("handoff", "server", "m1", &title) || title != "stale physical auto title" {
			t.Fatalf("zero state mutated title: %q", title)
		}
		if !st.Update(roots, logical, true, i18n.En, sameMachine) {
			t.Fatalf("first Update must report changed=true")
		}
		if st.Update(roots, logical, true, i18n.En, sameMachine) {
			t.Fatalf("identical Update must short-circuit with changed=false")
		}
		if !st.NormalizeTitle("handoff", "server", "m1", &title) || title != MainChatTitle(i18n.En) {
			t.Fatalf("updated state did not heal: %q", title)
		}
		if st.NormalizeTitle("handoff", "server", "m1", &title) {
			t.Fatalf("second normalize should be idempotent")
		}

		// Simulate transient ReadLogicalIndex error with empty cache: previously known segments stay intact.
		errLogical, logicalOK := ReadMainHandoffLogical(
			true,
			func(bool, ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
				return nil, nil, errors.New("db unavailable")
			},
			func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) { return nil, nil },
		)
		if logicalOK || len(errLogical) != 0 {
			t.Fatalf("ReadMainHandoffLogical error: logical=%v ok=%v", errLogical, logicalOK)
		}
		if st.Update(roots, errLogical, logicalOK, i18n.En, sameMachine) {
			t.Fatalf("transient logical read error with unchanged roots/lang should preserve cached segments without thrashing")
		}
		// Locale switch during transient DB error still heals cached logical segments!
		if !st.Update(roots, errLogical, logicalOK, i18n.Ja, sameMachine) {
			t.Fatalf("locale switch during transient error must report changed=true")
		}
		segTitle := "stale retired seg"
		if !st.NormalizeTitle("handoff", "server", "m1-seg-retired", &segTitle) || segTitle != MainChatTitle(i18n.Ja) {
			t.Fatalf("cached retired segment lost during transient ReadLogicalIndex error: got %q", segTitle)
		}

		// When a fresh segment arrives on recovery, Update reports changed=true and heals the new segment.
		recovered := append(slices.Clone(logical), db.LogicalConversation{
			MachineID: "server",
			SessionID: "m0-former",
			Segments:  []logwire.Segment{{MachineID: "server", SessionID: "m0-seg-new", State: "retired"}},
		})
		if !st.Update(roots, recovered, true, i18n.Ja, sameMachine) {
			t.Fatalf("recovered logical segment must report changed=true")
		}
		newSegTitle := "stale new seg"
		if !st.NormalizeTitle("handoff", "server", "m0-seg-new", &newSegTitle) || newSegTitle != MainChatTitle(i18n.Ja) {
			t.Fatalf("recovered segment not healed: got %q", newSegTitle)
		}
	})
}

func TestHandoffTargetTitleProperties(t *testing.T) {
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	rapid.Check(t, func(rt *rapid.T) {
		isMain := rapid.Bool().Draw(rt, "isMain")
		isTask := rapid.Bool().Draw(rt, "isTask")
		lang := rapid.SampledFrom(langs).Draw(rt, "lang")
		mainTitle := MainChatTitle(lang)
		candTitle := rapid.StringOfN(rapid.Rune(), 0, 120, -1).Draw(rt, "candTitle")
		sessionTitle := rapid.StringOfN(rapid.Rune(), 0, 120, -1).Draw(rt, "sessionTitle")
		shownTitle := rapid.StringOfN(rapid.Rune(), 0, 120, -1).Draw(rt, "shownTitle")

		got := HandoffTargetTitle(isMain, isTask, mainTitle, candTitle, sessionTitle, shownTitle)
		if isMain {
			if got != mainTitle {
				rt.Fatalf("isMain=true leaked non-main title: got %q want %q", got, mainTitle)
			}
			return
		}
		trimmedCand := strings.TrimSpace(candTitle)
		var expectedRaw string
		if isTask {
			expectedRaw = cmp.Or(sessionTitle, shownTitle, trimmedCand)
		} else {
			expectedRaw = cmp.Or(trimmedCand, sessionTitle, shownTitle)
		}
		want := textfmt.Clip(textfmt.OneLine(expectedRaw), 80)
		if got != want {
			rt.Fatalf("isMain=false isTask=%v: got %q want %q", isTask, got, want)
		}
	})
}

func TestMainHandoffNormalizationProperties(t *testing.T) {
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	kinds := []string{"handoff", "agent", "reply", "todo", "conclusion"}
	machines := []string{"m-default", "m-main", "m-other"}
	sessions := []string{"s-main", "s-rot", "s-former", "s-lead", "s-seg-1", "s-seg-2", "s-task"}

	rapid.Check(t, func(rt *rapid.T) {
		defaultM := rapid.SampledFrom([]string{"m-default", "m-main"}).Draw(rt, "defaultM")
		mainM := rapid.SampledFrom([]string{"m-default", "m-main"}).Draw(rt, "mainM")
		mainS := "s-main"
		rotS := rapid.SampledFrom([]string{"", "s-rot", "s-lead"}).Draw(rt, "rotS")
		formerS := rapid.SampledFrom([]string{"", "s-former", "s-lead"}).Draw(rt, "formerS")
		formerM := rapid.SampledFrom([]string{"", "m-default", "m-main"}).Draw(rt, "formerM")
		leadIsActive := rapid.Bool().Draw(rt, "leadIsActive")
		aliasOn := rapid.Bool().Draw(rt, "aliasOn")
		lang := rapid.SampledFrom(langs).Draw(rt, "lang")
		nextLang := rapid.SampledFrom(langs).Draw(rt, "nextLang")

		sameMachine := func(a, b string) bool {
			norm := func(x string) string {
				if aliasOn && x == "m-main-alias" {
					return mainM
				}
				return x
			}
			a, b = norm(a), norm(b)
			return a != "" && a == b
		}
		isLeader := func(sid string) bool { return leadIsActive && sid == "s-lead" }

		var former [][2]string
		if formerS != "" {
			former = [][2]string{{formerM, formerS}}
		}
		logical := []db.LogicalConversation{
			{
				MachineID: mainM,
				SessionID: mainS,
				Segments:  []logwire.Segment{{MachineID: mainM, SessionID: "s-seg-1", State: "retired"}},
			},
			{
				MachineID: defaultM,
				SessionID: "s-lead",
				Segments:  []logwire.Segment{{MachineID: defaultM, SessionID: "s-seg-2", State: "active"}},
			},
		}

		roots := MainHandoffRootRefs(defaultM, mainM, mainS, "", rotS, former, isLeader)
		refs := MainHandoffRefs(defaultM, mainM, mainS, "", rotS, former, isLeader, logical, sameMachine)

		// Property 1: non-handoff kinds NEVER mutate.
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		targetM := rapid.SampledFrom(append(slices.Clone(machines), "m-main-alias")).Draw(rt, "targetM")
		targetS := rapid.SampledFrom(sessions).Draw(rt, "targetS")
		origTitle := rapid.SampledFrom([]string{"stale auto", "Release Ops", MainChatTitle(lang), ""}).Draw(rt, "origTitle")

		got, changed := NormalizeHandoffSuggestionTargetTitle(kind, targetM, targetS, origTitle, lang, refs, sameMachine)
		if kind != "handoff" {
			if changed || got != origTitle {
				rt.Fatalf("non-handoff kind %q mutated: (%q, %v)", kind, got, changed)
			}
		}
		// Property 2: active non-main leader and different-machine sessions NEVER mutate.
		if leadIsActive && targetS == "s-lead" {
			if changed || got != origTitle {
				rt.Fatalf("active non-main leader %q mutated: (%q, %v)", targetS, got, changed)
			}
		}
		if targetM == "m-other" {
			if changed || got != origTitle {
				rt.Fatalf("other-machine session mutated: (%q, %v)", got, changed)
			}
		}
		// Property 3: current main and its retired segment ALWAYS normalize idempotently.
		for _, mainTarget := range [][2]string{{mainM, mainS}, {mainM, "s-seg-1"}} {
			healed, ch1 := NormalizeHandoffSuggestionTargetTitle("handoff", mainTarget[0], mainTarget[1], "stale auto", lang, refs, sameMachine)
			if !ch1 || healed != MainChatTitle(lang) {
				rt.Fatalf("main target %v failed to heal: (%q, %v)", mainTarget, healed, ch1)
			}
			healed2, ch2 := NormalizeHandoffSuggestionTargetTitle("handoff", mainTarget[0], mainTarget[1], healed, lang, refs, sameMachine)
			if ch2 || healed2 != healed {
				rt.Fatalf("main target %v not idempotent: (%q, %v)", mainTarget, healed2, ch2)
			}
		}

		// Property 4: MainHandoffTitleState.Update short-circuits on unchanged state and preserves segments on !logicalOK.
		var st MainHandoffTitleState
		if !st.Update(roots, logical, true, lang, sameMachine) {
			rt.Fatalf("initial Update must report changed=true")
		}
		if st.Update(roots, logical, true, lang, sameMachine) {
			rt.Fatalf("duplicate Update must report changed=false")
		}
		// Transient logical error with empty slice preserves s-seg-1 for unchanged roots.
		if st.Update(roots, nil, false, lang, sameMachine) {
			rt.Fatalf("transient !logicalOK with unchanged roots/lang must preserve segments and report changed=false")
		}
		segTitle := "stale auto"
		if !st.NormalizeTitle("handoff", mainM, "s-seg-1", &segTitle) || segTitle != MainChatTitle(lang) {
			rt.Fatalf("segment lost on !logicalOK: got %q", segTitle)
		}
		wantLangChanged := nextLang != lang
		if gotChanged := st.Update(roots, nil, false, nextLang, sameMachine); gotChanged != wantLangChanged {
			rt.Fatalf("lang %s->%s changed=%v want %v", lang, nextLang, gotChanged, wantLangChanged)
		}
	})
}

func TestSelectResolveAndMatchDeviceHelpers(t *testing.T) {
	type dev struct{ id, name, host string }
	devs := []dev{
		{"srv-1", "BuildBox", "build.local"},
		{"srv-2", "Workstation", "work.local"},
	}
	fields := func(d dev) (string, string, string) { return d.id, d.name, d.host }
	same := func(a, b string) bool { return a == b || (a == "srv-1" && b == "srv-1-alias") }
	if got, ok := MatchDevice(devs, "srv-1-alias", fields, same); !ok || got.id != "srv-1" {
		t.Fatalf("MatchDevice alias = (%+v, %v)", got, ok)
	}
	if got, ok := MatchDevice(devs, "workstation", fields, same); !ok || got.id != "srv-2" {
		t.Fatalf("MatchDevice name = (%+v, %v)", got, ok)
	}
	if got, ok := MatchDevice(devs, "BUILD.LOCAL", fields, same); !ok || got.id != "srv-1" {
		t.Fatalf("MatchDevice sshHost = (%+v, %v)", got, ok)
	}
	if _, ok := MatchDevice(devs, "  ", fields, same); ok {
		t.Fatalf("MatchDevice blank should not match")
	}

	type cand struct{ machine, session string }
	sessionsCalls := 0
	got := SelectHandoffTargets(
		[]cand{{"m1", "main"}, {"m1", "main"}, {"m1", "arch"}, {"m1", "self"}, {"m1", "lead"}},
		"self",
		map[string]string{"arch": "1"},
		true,
		func(c cand) (string, string) { return c.machine, c.session },
		func(raw string) (string, bool) { return raw, raw != "" },
		func(string, string) bool { return true },
		func(string) ([]proto.Session, error) {
			sessionsCalls++
			return []proto.Session{
				{SessionID: "main", Assistant: true},
				{SessionID: "lead", Assistant: true},
			}, nil
		},
		func(_ string, s proto.Session) bool { return s.Assistant },
		func(m string, c cand, _ proto.Session) string { return m + "/" + c.session },
	)
	if sessionsCalls != 1 || len(got) != 2 || got[0] != "m1/main" || got[1] != "m1/lead" {
		t.Fatalf("SelectHandoffTargets = %v (calls=%d)", got, sessionsCalls)
	}

	if _, _, reason := ResolveHandoffSession("", "m1", "", nil, nil, nil, nil, nil); !strings.Contains(reason, "requires both machine and session") {
		t.Fatalf("empty machine reason = %q", reason)
	}
	if _, _, reason := ResolveHandoffSession("m1", "s1", "", func(string) (string, bool) { return "", false }, nil, nil, nil, nil); !strings.Contains(reason, "not on this manager") {
		t.Fatalf("unknown machine reason = %q", reason)
	}
}
