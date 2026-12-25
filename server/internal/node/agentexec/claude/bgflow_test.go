package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubBgMeta struct {
	title           string
	promptTitle     string
	promptTitleSet  bool
	titleSource     string
	model           string
	surface         string
	cwd             string
	first           string
	activity        time.Time
	doing           string
	doingAt         time.Time
	doingWords      string
	turnErrText     string
	turnErrKind     string
	turnErrCode     string
	turnErrResetsAt time.Time
	turnErrResumes  bool
	turnErrAfter    bool
	queue           []string
	wake            bool
	loop            *proto.LoopInfo
	goal            *proto.GoalInfo
	plan            *proto.PlanInfo
	modelFallback   *proto.ModelRefusal
	lastText        string
	agentIntroduced bool
	mode            string
	modeFromHead    bool
	modeAt          time.Time
}

func (m stubBgMeta) Title() string                      { return m.title }
func (m stubBgMeta) PromptTitle() (string, bool)        { return m.promptTitle, m.promptTitleSet }
func (m stubBgMeta) TitleSource() string                { return m.titleSource }
func (m stubBgMeta) Model() string                      { return m.model }
func (m stubBgMeta) Surface() string                    { return m.surface }
func (m stubBgMeta) Cwd() string                        { return m.cwd }
func (m stubBgMeta) First() string                      { return m.first }
func (m stubBgMeta) Activity() time.Time                { return m.activity }
func (m stubBgMeta) Doing() (string, time.Time, string) { return m.doing, m.doingAt, m.doingWords }
func (m stubBgMeta) TurnError() (string, string, string, time.Time, bool, bool) {
	return m.turnErrText, m.turnErrKind, m.turnErrCode, m.turnErrResetsAt, m.turnErrResumes, m.turnErrAfter
}
func (m stubBgMeta) Queue() []string                    { return m.queue }
func (m stubBgMeta) Wake() bool                         { return m.wake }
func (m stubBgMeta) Loop() *proto.LoopInfo              { return m.loop }
func (m stubBgMeta) Goal() *proto.GoalInfo              { return m.goal }
func (m stubBgMeta) Plan() *proto.PlanInfo              { return m.plan }
func (m stubBgMeta) ModelFallback() *proto.ModelRefusal { return m.modelFallback }
func (m stubBgMeta) LastText() string                   { return m.lastText }
func (m stubBgMeta) AgentIntroduced() bool              { return m.agentIntroduced }
func (m stubBgMeta) Mode() string                       { return m.mode }
func (m stubBgMeta) ModeFromHead() bool                 { return m.modeFromHead }
func (m stubBgMeta) ModeAt() time.Time                  { return m.modeAt }

type fakeBgHost struct {
	live              []BgProc
	foundByID         map[string]BgProc
	liveByPID         map[int]BgProc
	envByPID          map[int]map[string]string
	enabledKinds      map[string]bool
	lastPane          map[string]string
	paneCurrent       map[string]bool
	paneOtherSession  map[string]bool
	paneOtherRuntime  map[string]bool
	skipBlocked       map[string]bool
	transcriptByID    map[string]string
	metaByPath        map[string]BgMetaView
	desktopIdx        desktop.ClaudeDesktopIndex
	desktopUnread     map[string]bool
	pluginCaps        map[string]BgPluginCaps
	heldConfirmed     map[string]bool
	outsideListed     map[string]bool
	owner             bool
	ownerUserInput    bool
	ownerRelayReason  string
	pluginSendOK      bool
	pluginSendWhy     string
	queued            bool
	relayExecutable   string
	sentPeerVoice     peer.Voice
	sentPeerText      string
	sentPeerPriority  string
	sentPeerErr       error
	peerSendHook      func(p peer.Peer, id, text, priority string) error
	argvByPID         map[int][]string
	home              string
	sourceDelivery    string
	visiblePaneText   string
	visiblePaneErr    error
	hostPaneReadable  bool
	agentPane         string
	agentIsClaude     bool
	agentOK           bool
	canStopOutsideCLI bool
}

func (h *fakeBgHost) LiveClaudes() []BgProc { return h.live }
func (h *fakeBgHost) FindLiveClaudeBySessionID(id string) BgProc {
	return h.foundByID[id]
}
func (h *fakeBgHost) LiveClaudeForPID(pid int) (BgProc, bool) {
	c, ok := h.liveByPID[pid]
	return c, ok
}
func (h *fakeBgHost) PaneEnvOfPID(pid int) map[string]string { return h.envByPID[pid] }
func (h *fakeBgHost) EnginePaneRefs(env map[string]string) []string {
	if p := env["HERDR_PANE_ID"]; p != "" {
		return []string{p}
	}
	return nil
}
func (h *fakeBgHost) HostKindEnabled(kind string) bool {
	if h.enabledKinds == nil {
		return true
	}
	return h.enabledKinds[kind]
}
func (h *fakeBgHost) HostPaneReadable(string) bool { return h.hostPaneReadable }
func (h *fakeBgHost) AgentPane(string) (string, bool, bool) {
	return h.agentPane, h.agentIsClaude, h.agentOK
}
func (h *fakeBgHost) PaneCaller(string) string        { return "" }
func (h *fakeBgHost) PanePID(string) int              { return 0 }
func (h *fakeBgHost) ClaudeAgentInRefs([]string) bool { return false }
func (h *fakeBgHost) GraceObserve(int, string, time.Time, time.Duration, time.Duration) bool {
	return false
}
func (h *fakeBgHost) LastPane(id string) string { return h.lastPane[id] }
func (h *fakeBgHost) PaneAgentMaps(string) (map[string]bool, map[string]bool, map[string]bool) {
	return h.paneCurrent, h.paneOtherSession, h.paneOtherRuntime
}
func (h *fakeBgHost) ReadVisiblePane(context.Context, string) (string, error) {
	return h.visiblePaneText, h.visiblePaneErr
}
func (h *fakeBgHost) MetaNow(path string, _ os.FileInfo) BgMetaView { return h.metaByPath[path] }
func (h *fakeBgHost) ProcessArgv(pid int) ([]string, error) {
	if args, ok := h.argvByPID[pid]; ok {
		return args, nil
	}
	return nil, os.ErrNotExist
}
func (h *fakeBgHost) Home() string                              { return h.home }
func (h *fakeBgHost) SourceDeliveryMode(context.Context) string { return h.sourceDelivery }
func (h *fakeBgHost) SaveImages([]proto.Image) ([]string, error) {
	return nil, nil
}
func (h *fakeBgHost) TranscriptPath(id string) string { return h.transcriptByID[id] }
func (h *fakeBgHost) PendingOutsideAsk(BgProc) bool   { return false }
func (h *fakeBgHost) HasOwnerDelivery(context.Context) bool {
	return h.owner
}
func (h *fakeBgHost) SetOwnerDelivery(_ context.Context, userInput bool, reason string) {
	h.ownerUserInput = userInput
	h.ownerRelayReason = reason
}
func (h *fakeBgHost) CcPluginSend(context.Context, BgProc, string, string) (bool, string) {
	return h.pluginSendOK, h.pluginSendWhy
}
func (h *fakeBgHost) CcPluginInterrupt(context.Context, BgProc, string) bool { return false }
func (h *fakeBgHost) MarkSendQueued(context.Context)                         { h.queued = true }
func (h *fakeBgHost) RelayExecutable() string                                { return h.relayExecutable }
func (h *fakeBgHost) PeerSendAt(_ context.Context, p peer.Peer, id, text, priority string) error {
	h.sentPeerVoice = p.Voice()
	h.sentPeerText = text
	h.sentPeerPriority = priority
	if h.peerSendHook != nil {
		return h.peerSendHook(p, id, text, priority)
	}
	return h.sentPeerErr
}
func (h *fakeBgHost) AddHeldSend(context.Context, string, string, int64, time.Time) {}
func (h *fakeBgHost) SetOutsideListed(listed map[string]bool)                       { h.outsideListed = listed }
func (h *fakeBgHost) SkipBlockedHerdrSession(_, sess string) bool                   { return h.skipBlocked[sess] }
func (h *fakeBgHost) TranscriptPathIn(id string) string                             { return h.transcriptByID[id] }
func (h *fakeBgHost) PassStat(path string) (os.FileInfo, error)                     { return os.Stat(path) }
func (h *fakeBgHost) Meta(path string, _ os.FileInfo) BgMetaView                    { return h.metaByPath[path] }
func (h *fakeBgHost) ReadDesktopIndex() desktop.ClaudeDesktopIndex                  { return h.desktopIdx }
func (h *fakeBgHost) DesktopTurnUnread(id string, _ desktop.ClaudeDesktopIndex) bool {
	return h.desktopUnread[id]
}
func (h *fakeBgHost) ShownModel(_, model string) string          { return model }
func (h *fakeBgHost) CcPluginCaps(id string, _ int) BgPluginCaps { return h.pluginCaps[id] }
func (h *fakeBgHost) CanStopOutsideClaude(BgProc) bool           { return h.canStopOutsideCLI }
func (h *fakeBgHost) ObservedEffort(string) (string, int64, int) {
	return "", 0, 0
}
func (h *fakeBgHost) DialogOn(string, string) string { return "" }
func (h *fakeBgHost) HasActiveCard(string) bool      { return false }
func (h *fakeBgHost) HasOutsideAsk(string) bool      { return false }
func (h *fakeBgHost) ReconcileHeldConfirmed(id string, _ BgProc, _ time.Time) bool {
	return h.heldConfirmed[id]
}
func (h *fakeBgHost) SetSessionContext(*proto.Session, BgMetaView) {}
func (h *fakeBgHost) OrcaNote(string, string, string)              {}
func (h *fakeBgHost) CurrentModesWithEffort(string, BgMetaView, string, time.Time) (string, string) {
	return "", ""
}
func (h *fakeBgHost) SetBackground(*proto.Session, BgMetaView) {}
func (h *fakeBgHost) SetBackgroundWait(*proto.Session)         {}
func (h *fakeBgHost) SubagentsInPass(string) []proto.Subagent  { return nil }
func (h *fakeBgHost) DecorateClaudeDesktop(*proto.Session, desktop.ClaudeDesktopIndex, map[string]string) {
}
func (h *fakeBgHost) DecorateIn(*proto.Session) {}

// TestClaudeBgPlaceholderStartedAtAndGuards is the migrated pure white-box
// test from node/claudebg_placeholder_test.go covering placeholder timestamp
// fallback, deduplication, seen-set filtering and OutsideSource guards.
func TestClaudeBgPlaceholderStartedAtAndGuards(t *testing.T) {
	const sidA = "00000000-0000-4000-8000-00000000000a"
	home := t.TempDir()
	started := time.Now().Add(-time.Minute).Truncate(time.Millisecond).UTC()
	h := &fakeBgHost{home: home}
	f := NewBgFlow(h)
	c := NewBgProc(0, sidA, "", home, "Starting session", "", "bg", "busy", 0, "", "", false, started.UnixMilli(), "", "", 0, "", "")

	rows := f.SessionsIn([]BgProc{c, c}, nil, nil, nil, 0, time.Minute)
	if len(rows) != 1 || !rows[0].UpdatedAt.Equal(started) || rows[0].Title != c.Name() {
		t.Fatalf("started placeholder: %+v", rows)
	}
	if !h.outsideListed[sidA] {
		t.Fatalf("outsideListed did not mark %s: %v", sidA, h.outsideListed)
	}
	if rows := f.SessionsIn([]BgProc{c}, nil, map[string]bool{sidA: true}, nil, 0, time.Minute); len(rows) != 0 {
		t.Fatalf("pane-owned placeholder duplicated: %+v", rows)
	}
	for _, tc := range []struct {
		name string
		proc BgProc
	}{
		{"sdk", NewBgProc(0, sidA, "sdk-go", home, "Starting session", "", "interactive", "busy", 0, "", "", false, started.UnixMilli(), "", "", 0, "", "")},
		{"spare", NewBgProc(0, sidA, "", home, "Starting session", "", "bg", "busy", 0, "", "", true, started.UnixMilli(), "", "", 0, "", "")},
		{"parked", NewBgProc(0, sidA, "", home, "Starting session", "", "bg", "busy", 0, "parked", "", false, started.UnixMilli(), "", "", 0, "", "")},
		{"invalid", NewBgProc(0, "../invalid", "", home, "Starting session", "", "bg", "busy", 0, "", "", false, started.UnixMilli(), "", "", 0, "", "")},
	} {
		if rows := f.SessionsIn([]BgProc{tc.proc}, nil, nil, nil, 0, time.Minute); len(rows) != 0 {
			t.Fatalf("%s process listed: %+v", tc.name, rows)
		}
	}
}

func TestDrivenClaudePaneOwnershipPure(t *testing.T) {
	const (
		sidA = "00000000-0000-4000-8000-00000000000a"
		sidB = "00000000-0000-4000-8000-00000000000b"
	)
	const validStart = "12345"
	verified := FileStart(validStart) != ""

	cases := []struct {
		name      string
		setup     func(h *fakeBgHost)
		wantPane  string
		wantAllow bool
	}{
		{
			name: "clear or resume with lagging pane",
			setup: func(h *fakeBgHost) {
				p := NewBgProc(101, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				h.live = []BgProc{p}
				h.liveByPID = map[int]BgProc{101: p}
				h.envByPID = map[int]map[string]string{101: {"HERDR_PANE_ID": "w1:p1"}}
				h.paneOtherSession = map[string]bool{"w1:p1": true}
			},
			wantPane:  "w1:p1",
			wantAllow: verified,
		},
		{
			name: "missing start cannot supersede lagging pane",
			setup: func(h *fakeBgHost) {
				p := NewBgProc(101, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, "", "", 0, "", "")
				h.live = []BgProc{p}
				h.liveByPID = map[int]BgProc{101: p}
				h.envByPID = map[int]map[string]string{101: {"HERDR_PANE_ID": "w1:p1"}}
				h.paneOtherSession = map[string]bool{"w1:p1": true}
			},
			wantAllow: false,
		},
		{
			name: "reused PID with different live session rejected",
			setup: func(h *fakeBgHost) {
				stale := NewBgProc(101, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				reused := NewBgProc(101, sidB, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				h.live = []BgProc{stale}
				h.liveByPID = map[int]BgProc{101: reused}
				h.envByPID = map[int]map[string]string{101: {"HERDR_PANE_ID": "w1:p1"}}
				h.paneOtherSession = map[string]bool{"w1:p1": true}
			},
			wantAllow: false,
		},
		{
			name: "argv fallback alone cannot override lagging pane",
			setup: func(h *fakeBgHost) {
				h.foundByID = map[string]BgProc{sidA: NewBgProc(101, "", "", "", "", "", "", "", 0, "", "", false, 0, "", "", 0, "", "")}
				h.envByPID = map[int]map[string]string{101: {"HERDR_PANE_ID": "w1:p1"}}
				h.paneOtherSession = map[string]bool{"w1:p1": true}
			},
			wantAllow: false,
		},
		{
			name: "competing live session in same pane rejected",
			setup: func(h *fakeBgHost) {
				pA := NewBgProc(101, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				pB := NewBgProc(102, sidB, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				h.live = []BgProc{pA, pB}
				h.liveByPID = map[int]BgProc{101: pA, 102: pB}
				h.envByPID = map[int]map[string]string{
					101: {"HERDR_PANE_ID": "w1:p1"},
					102: {"HERDR_PANE_ID": "w1:p1"},
				}
			},
			wantAllow: false,
		},
		{
			name: "another runtime owns pane rejected",
			setup: func(h *fakeBgHost) {
				p := NewBgProc(101, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				h.live = []BgProc{p}
				h.liveByPID = map[int]BgProc{101: p}
				h.envByPID = map[int]map[string]string{101: {"HERDR_PANE_ID": "w1:p1"}}
				h.paneOtherRuntime = map[string]bool{"w1:p1": true}
				h.paneOtherSession = map[string]bool{"w1:p1": true}
			},
			wantAllow: false,
		},
		{
			name: "bg and spare processes ignored",
			setup: func(h *fakeBgHost) {
				bg := NewBgProc(101, sidA, "cli", "/w", "", "", "bg", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				spare := NewBgProc(102, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", true, 0, validStart, "", 0, "", "")
				h.live = []BgProc{bg, spare}
				h.envByPID = map[int]map[string]string{
					101: {"HERDR_PANE_ID": "w1:p1"},
					102: {"HERDR_PANE_ID": "w1:p2"},
				}
			},
			wantAllow: false,
		},
		{
			name: "prefers last pane over current and first",
			setup: func(h *fakeBgHost) {
				p1 := NewBgProc(101, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				p2 := NewBgProc(102, sidA, "cli", "/w", "", "", "interactive", "idle", 0, "", "", false, 0, validStart, "", 0, "", "")
				h.live = []BgProc{p1, p2}
				h.envByPID = map[int]map[string]string{
					101: {"HERDR_PANE_ID": "w1:p1"},
					102: {"HERDR_PANE_ID": "w1:p2"},
				}
				h.paneCurrent = map[string]bool{"w1:p1": true}
				h.lastPane = map[string]string{sidA: "w1:p2"}
			},
			wantPane:  "w1:p2",
			wantAllow: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeBgHost{}
			tc.setup(h)
			pane, ok := NewBgFlow(h).DrivenClaudePane(sidA)
			if ok != tc.wantAllow || (ok && pane != tc.wantPane) {
				t.Fatalf("DrivenClaudePane = (%q, %v), want (%q, %v)", pane, ok, tc.wantPane, tc.wantAllow)
			}
		})
	}
}

func TestOutsideClaudeTitlePrecedenceAndEmptyTranscript(t *testing.T) {
	const sidA = "00000000-0000-4000-8000-00000000000a"
	dir := t.TempDir()
	transcriptPath := filepath.Join(dir, sidA+".jsonl")
	if err := os.WriteFile(transcriptPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	emptyMod := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(transcriptPath, emptyMod, emptyMod); err != nil {
		t.Fatal(err)
	}

	// Derived name loses to first prompt via Untitled.
	h := &fakeBgHost{
		transcriptByID: map[string]string{sidA: transcriptPath},
		metaByPath: map[string]BgMetaView{
			transcriptPath: stubBgMeta{first: "what is this repository for", titleSource: "prompt"},
		},
	}
	proc := NewBgProc(10, sidA, "cli", dir, "home-a8", "derived", "interactive", "idle", 0, "", "", false, 0, "", "", 0, "", "")
	rows := NewBgFlow(h).SessionsIn([]BgProc{proc}, nil, nil, nil, 0, time.Minute)
	if len(rows) != 1 || rows[0].Title != "what is this repository for" || rows[0].TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("derived name over first prompt: %+v", rows)
	}

	// Explicit user/peer/auto/"" name wins over first prompt.
	for _, src := range []string{"user", "peer", "auto", ""} {
		named := NewBgProc(10, sidA, "cli", dir, "release-check", src, "interactive", "idle", 0, "", "", false, 0, "", "", 0, "", "")
		rows := NewBgFlow(h).SessionsIn([]BgProc{named}, nil, nil, nil, 0, time.Minute)
		if len(rows) != 1 || rows[0].Title != "release-check" {
			t.Fatalf("nameSource %q: got %+v", src, rows)
		}
	}

	// Empty transcript with no prompt keeps derived name and file modtime fallback.
	h.metaByPath[transcriptPath] = stubBgMeta{}
	rows = NewBgFlow(h).SessionsIn([]BgProc{proc}, nil, nil, nil, 0, time.Minute)
	if len(rows) != 1 || rows[0].Title != "home-a8" || rows[0].Rev != 0 || !rows[0].UpdatedAt.Equal(emptyMod) {
		t.Fatalf("empty transcript fallback: %+v", rows)
	}
}

func TestBgFlowDesktopArchivedAndPluginCaps(t *testing.T) {
	const sidA = "00000000-0000-4000-8000-00000000000a"
	h := &fakeBgHost{
		desktopIdx: desktop.ClaudeDesktopIndex{
			Visible:   map[string]bool{sidA: false},
			Scheduled: map[string]bool{sidA: true},
		},
		pluginCaps: map[string]BgPluginCaps{
			sidA: NewBgPluginCaps(true, true, true, false, true),
		},
		heldConfirmed: map[string]bool{sidA: true},
	}
	proc := NewBgProc(22, sidA, "claude-desktop", "/w", "desk", "user", "interactive", "idle", 0, "", "", false, 0, "", "", 0, "", "")
	rows := NewBgFlow(h).SessionsIn([]BgProc{proc}, nil, nil, nil, 0, time.Minute)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	s := rows[0]
	if !s.Archived || s.Status != proto.StatusIdle || !s.AsksRead || s.CanFork {
		t.Fatalf("archived desktop settle failed: %+v", s)
	}
	if !s.AgentIntroduced() {
		t.Fatal("scheduled desktop session must set AgentIntroduced")
	}
	if s.Capabilities == nil || !s.Capabilities.Send || !s.Capabilities.PluginInput || !s.Capabilities.Approve || s.Capabilities.Model == nil || !*s.Capabilities.Model {
		t.Fatalf("plugin caps not projected: %+v", s.Capabilities)
	}
}

func TestBgPurePermissionClassTuiAndWindow(t *testing.T) {
	// PermissionClass
	for mode, want := range map[string]string{
		proto.ModeBypass:  peer.ModeBypass,
		proto.ModeDefault: peer.ModePrompting,
		"acceptEdits":     peer.ModePrompting,
		"auto":            peer.ModePrompting,
		"dontAsk":         peer.ModePrompting,
		"plan":            "",
		"":                "",
	} {
		if got := PermissionClass(mode); got != want {
			t.Errorf("PermissionClass(%q) = %q, want %q", mode, got, want)
		}
	}

	// FileStart platform behavior
	if FileStart("") != "" {
		t.Fatal("FileStart empty must return empty")
	}
	switch runtime.GOOS {
	case "linux":
		if got := FileStart("98765"); got != "linux:98765" {
			t.Fatalf("linux FileStart = %q", got)
		}
	case "windows":
		if got := FileStart("98765"); got != "windows:98765" {
			t.Fatalf("windows FileStart = %q", got)
		}
		if got := FileStart("abc"); got != "" {
			t.Fatalf("windows non-numeric FileStart = %q, want empty", got)
		}
	default:
		if got := FileStart("98765"); got != "" {
			t.Fatalf("other FileStart = %q, want empty", got)
		}
	}

	// TuiMode & TuiPromptingScreen
	screenBypass := "────────\n❯ hello\n────────\n  bypass permissions on (shift+tab to cycle)"
	if got := TuiMode(screenBypass); got != "bypassPermissions" {
		t.Fatalf("TuiMode(bypass) = %q", got)
	}
	screenDraft := "────────\n❯ drafting something\n────────\n  custom hint"
	if got := TuiMode(screenDraft); got != "" || !TuiPromptingScreen(screenDraft) {
		t.Fatalf("draft prompting screen: mode=%q prompting=%v", got, TuiPromptingScreen(screenDraft))
	}

	// SetClaudeProcessWindow
	s := proto.Session{ContextWindow: 200_000}
	SetClaudeProcessWindow(&s, map[string]string{
		"CLAUDE_CODE_MAX_CONTEXT_TOKENS":  "150000",
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "120000",
	})
	if s.ContextWindow != 120_000 {
		t.Fatalf("ContextWindow = %d, want 120000", s.ContextWindow)
	}
}

func TestSettingsDefaultModeHierarchy(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "proj")
	cfgDir := filepath.Join(home, "cfg")
	managedDir := filepath.Join(home, "managed.d")
	for _, d := range []string{filepath.Join(cwd, ".claude"), cfgDir, managedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"permissions":{"defaultMode":"bypassPermissions"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SettingsDefaultMode(nil, nil, nil, cwd, cfgDir, home); got != proto.ModeBypass {
		t.Fatalf("configDir bypass = %q, want bypassPermissions", got)
	}

	// Inline --settings disableBypassPermissionsMode blocks bypassPermissions.
	if got := SettingsDefaultMode(nil, nil, []string{"--settings", `{"permissions":{"disableBypassPermissionsMode":"disable"}}`}, cwd, cfgDir, home); got != "" {
		t.Fatalf("disableBypassPermissionsMode = %q, want empty", got)
	}

	// Project local settings override configDir settings.
	if err := os.WriteFile(filepath.Join(cwd, ".claude", "settings.local.json"), []byte(`{"permissions":{"defaultMode":"acceptEdits"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SettingsDefaultMode(nil, nil, nil, cwd, cfgDir, home); got != "acceptEdits" {
		t.Fatalf("project local = %q, want acceptEdits", got)
	}

	// Managed drop-in overrides project local.
	if err := os.WriteFile(filepath.Join(managedDir, "01.json"), []byte(`{"permissions":{"defaultMode":"plan"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SettingsDefaultMode(nil, [][]string{{managedDir}}, nil, cwd, cfgDir, home); got != proto.ModePlan {
		t.Fatalf("managed drop-in = %q, want plan", got)
	}
}

func TestLastTranscriptPermissionModePure(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sess.jsonl")
	content := strings.Join([]string{
		`{"type":"permission-mode","permissionMode":"default","timestamp":"2026-12-25T09:00:00Z"}`,
		`{"type":"user","permissionMode":"bypassPermissions","timestamp":"2026-12-25T09:05:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"user","isSidechain":true,"permissionMode":"default","timestamp":"2026-12-25T09:06:00Z","message":{"role":"user","content":"side"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	mode, ts := LastTranscriptPermissionMode(p, st.Size())
	if mode != proto.ModeBypass || ts.IsZero() {
		t.Fatalf("LastTranscriptPermissionMode = (%q, %v), want bypassPermissions", mode, ts)
	}
}

func TestInterruptOutsideUsesPromptsAndVoice(t *testing.T) {
	const sidA = "00000000-0000-4000-8000-00000000000a"
	dir := t.TempDir()
	transcriptPath := filepath.Join(dir, sidA+".jsonl")
	if err := os.WriteFile(transcriptPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	proc := NewBgProc(99, sidA, "cli", dir, "", "", "interactive", "busy", 0, "", "", false, 0, "", "/tmp/sock", 1, "", dir)
	for _, tc := range []struct {
		name      string
		owner     bool
		wantStop  string
		wantOwner bool
	}{
		{"owner stop", true, prompts.PeerStop(), true},
		{"relay stop", false, prompts.PeerRelayStop(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeBgHost{
				live:           []BgProc{proc},
				transcriptByID: map[string]string{sidA: transcriptPath},
				owner:          tc.owner,
				peerSendHook: func(_ peer.Peer, _ string, text, _ string) error {
					line := `{"type":"queue-operation","content":"` + peer.Needle(text) + `"}` + "\n"
					return os.WriteFile(transcriptPath, []byte(line), 0o600)
				},
			}
			out := NewBgFlow(h).InterruptOutside(context.Background(), sidA, time.Second, 0, time.Minute)
			if !out.Handled() || out.Kind() != BgOutcomeOK {
				t.Fatalf("InterruptOutside = %+v, want handled OK", out)
			}
			if h.sentPeerText != tc.wantStop || h.sentPeerVoice.Owner() != tc.wantOwner || h.sentPeerPriority != peer.Now {
				t.Fatalf("sent text=%q owner=%v prio=%q, want text=%q owner=%v prio=%q",
					h.sentPeerText, h.sentPeerVoice.Owner(), h.sentPeerPriority, tc.wantStop, tc.wantOwner, peer.Now)
			}
			_ = os.Truncate(transcriptPath, 0)
		})
	}
}
