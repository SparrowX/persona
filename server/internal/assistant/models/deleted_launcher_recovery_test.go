package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeletingManagedLauncherPrunesStaleModelPicksAndPins(t *testing.T) {
	s, f := pickFixtureM8(t)
	ctx := t.Context()
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-old", Agent: "claude", BaseURL: "https://old.example", APIKey: "sk-old"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
	)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})
	f.setSessions("server",
		proto.Session{SessionID: "main", Assistant: true, Agent: "claude", Launcher: "gw-old"},
		proto.Session{SessionID: "side-old", Assistant: true, Agent: "claude", Launcher: "gw-old"},
		proto.Session{SessionID: "side-keep", Assistant: true, Agent: "claude", Launcher: "gw-new"},
	)

	now := time.Now().UTC()
	if err := s.SetModelPick(ctx, "main", &ModelPick{MachineID: "server", Launcher: "gw-old", Model: "m-old", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-old", &ModelPick{MachineID: "server", Launcher: "gw-old", Model: "m-old", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConversationPin(ctx, "side-old", ModelPick{MachineID: "server", Launcher: "gw-old"}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-keep", &ModelPick{MachineID: "server", Launcher: "gw-new", Model: "m-new", At: now}); err != nil {
		t.Fatal(err)
	}

	r := appRequestM8(t, s, http.MethodDelete, "/api/v1/launchers/gw-old", "", "en")
	if r.Code != http.StatusOK {
		t.Fatalf("DELETE gw-old: %d %s", r.Code, r.Body.String())
	}

	if p, ok := s.ModelPickOf(ctx, "server", "main"); ok {
		t.Fatalf("main still holds deleted launcher pick: %+v", p)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-old"); ok {
		t.Fatalf("side-old still holds deleted launcher pick: %+v", p)
	}
	if s.ConversationPinned(ctx, "server", "side-old") {
		t.Fatal("side-old pin was not cleared with its pruned pick")
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-keep"); !ok || p.Launcher != "gw-new" {
		t.Fatalf("unrelated pick changed: %+v ok=%v", p, ok)
	}
}

type revMemStore struct {
	*platformtest.MemStore
	revs map[string]int64
}

func (s *revMemStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	found, err := s.Setting(ctx, key, out)
	return s.revs[key], found, err
}

func (s *revMemStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	for k, rev := range expected {
		if s.revs[k] != rev {
			return s.revs, false, nil
		}
	}
	for k, v := range values {
		if err := s.PutSetting(ctx, k, v); err != nil {
			return nil, false, err
		}
		if s.revs == nil {
			s.revs = map[string]int64{}
		}
		s.revs[k]++
	}
	return s.revs, true, nil
}

type dirLeadHost struct {
	Host
	leads map[string]bool
}

func (h dirLeadHost) IsDirectionLead(_ context.Context, sid string) bool { return h.leads[sid] }

func TestDeletingManagedLauncherPrunesDirectionPins(t *testing.T) {
	f := newFakeHub().withMachine()
	st := &revMemStore{MemStore: &platformtest.MemStore{}}
	s := newServiceOnM8(t, f, st)
	s.host = dirLeadHost{Host: s.host, leads: map[string]bool{"lead-old": true, "lead-keep": true}}
	ctx := t.Context()
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-old", Agent: "claude", BaseURL: "https://old.example", APIKey: "sk-old"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
	)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})
	if _, err := s.writeDirectionPin(ctx, "lead-old", &assistantwire.ModelDirectionPin{DirectionID: "lead-old", Provider: "launcher.gw-old", Model: "m-old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writeDirectionPin(ctx, "lead-keep", &assistantwire.ModelDirectionPin{DirectionID: "lead-keep", Provider: "launcher.gw-new", Model: "m-new"}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/launchers/gw-old", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	f.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE gw-old: %d %s", w.Code, w.Body.String())
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-old"); ok {
		t.Fatalf("lead-old still pinned to deleted launcher: %+v", pin)
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-keep"); !ok || pin.Provider != "launcher.gw-new" {
		t.Fatalf("lead-keep direction pin changed: %+v ok=%v", pin, ok)
	}
}

func TestDisablingDiscoveredLauncherPrunesStaleModelPicks(t *testing.T) {
	s, f := pickFixtureM8(t)
	s.discoveredAllowAll = false
	ctx := t.Context()

	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin"},
		{Name: "cc-disc", Agent: "claude", Source: "zshrc", BaseURL: "https://disc.example"},
		{Name: "cc-keep", Agent: "claude", Source: "zshrc", BaseURL: "https://keep.example"},
	}
	f.mu.Unlock()
	s.models.ZshrcMu.Lock()
	s.models.Zshrc = map[string][]proto.Launcher{
		"server": slices.Clone(f.launcherList),
	}
	s.models.ZshrcMu.Unlock()

	optIn := discoveredOptInStore{
		Version:     discoveredOptInVersion,
		Initialized: true,
		Enabled: []discoveredOptInEntry{
			{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "cc-disc"), Machine: "server", Source: "zshrc", Launcher: "cc-disc", Enabled: true},
			{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "cc-keep"), Machine: "server", Source: "zshrc", Launcher: "cc-keep", Enabled: true},
		},
	}
	if err := s.host.Store().PutSetting(ctx, discoveredOptInKey, optIn); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-disc", &ModelPick{MachineID: "server", Launcher: "cc-disc", Model: "m1", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-keep", &ModelPick{MachineID: "server", Launcher: "cc-keep", Model: "m2", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(putDiscoveredRequest{
		Machine:    "server",
		Source:     "zshrc",
		Launcher:   "cc-disc",
		EnabledRaw: json.RawMessage("false"),
	})
	r := appRequestM8(t, s, http.MethodPut, "/api/v1/execution/discovered", string(raw), "en")
	if r.Code != http.StatusOK {
		t.Fatalf("PUT discovered disable: %d %s", r.Code, r.Body.String())
	}

	if p, ok := s.ModelPickOf(ctx, "server", "side-disc"); ok {
		t.Fatalf("disabled discovered launcher pick was not pruned: %+v", p)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-keep"); !ok || p.Launcher != "cc-keep" {
		t.Fatalf("enabled discovered launcher pick was affected: %+v ok=%v", p, ok)
	}
}

func TestInheritSendModelFallsBackWhenSideRowLauncherDeleted(t *testing.T) {
	ctx := t.Context()
	s, f := profileFixture(t)
	// Machine has gw-b (API-key Claude gateway) and cx (Codex). "removed-gw" is gone from both managed and shell lists.
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "cx", Agent: "codex", Source: "zshrc"},
	}
	f.mu.Unlock()
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "claude-sonnet-5-5"})

	t.Run("same-engine default replaces deleted side row launcher", func(t *testing.T) {
		row := proto.Session{SessionID: "side-deleted", Assistant: true, Agent: "claude", Launcher: "removed-gw", Model: "old-model", Effort: "low"}
		p := map[string]any{"text": "continue"}
		l, inherited, err := s.InheritSendModel(ctx, "server", s.DefaultOf("assistant"), row, p, false, false)
		if err != nil || inherited || l != "" || p["launcher"] != nil {
			t.Fatalf("got l=%q inherited=%v err=%v p=%v, want empty launcher so default applies", l, inherited, err, p)
		}
	})

	t.Run("cross-engine default never silently replaces deleted side row launcher", func(t *testing.T) {
		setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.cx", Model: "gpt-5"})
		t.Cleanup(func() {
			setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "claude-sonnet-5-5"})
		})
		row := proto.Session{SessionID: "side-deleted", Assistant: true, Agent: "claude", Launcher: "removed-gw", Model: "old-model"}
		p := map[string]any{"text": "continue"}
		l, inherited, err := s.InheritSendModel(ctx, "server", s.DefaultOf("assistant"), row, p, false, false)
		if err != nil || inherited || l != "removed-gw" || p["launcher"] != "removed-gw" {
			t.Fatalf("cross-engine fallback unexpectedly dropped removed-gw: l=%q inherited=%v err=%v p=%v", l, inherited, err, p)
		}
	})

	t.Run("existing managed out-of-scope launcher is still inherited for explicit refusal", func(t *testing.T) {
		// gw-key is still in StoredLaunchers (configured with OwnServiceSkip), not deleted.
		row := proto.Session{SessionID: "side-own", Assistant: true, Agent: "claude", Launcher: "gw-key", Model: "old-model"}
		p := map[string]any{"text": "continue"}
		l, inherited, err := s.InheritSendModel(ctx, "server", s.DefaultOf("assistant"), row, p, false, false)
		if err != nil || inherited || l != "gw-key" || p["launcher"] != "gw-key" {
			t.Fatalf("configured managed launcher was not inherited: l=%q inherited=%v err=%v p=%v", l, inherited, err, p)
		}
	})
}

func TestResetLogicalPickRecoversDeletedLauncherForSideConversation(t *testing.T) {
	ctx := t.Context()

	t.Run("prune context recovers non-default side segment to same-engine default", func(t *testing.T) {
		h := newLogicalUnlockHost()
		c := New(h)
		putLaunchers(t, c,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
		)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})

		got := c.ResetLogicalPick(withRemovedLauncherPrune(ctx), "assistant", false, "server", "server", "gw-old", "claude", "claude", "gw-old", func(l string) (string, error) {
			if l == "gw-new" {
				return "claude", nil
			}
			return "", nil
		})
		if got.Launcher != "gw-new" || got.Runtime != "claude" || got.Channel != "gw-new" || got.Model != "" || got.Effort != "" {
			t.Fatalf("ResetLogicalPick = %+v, want launcher=gw-new runtime=claude channel=gw-new model='' effort=''", got)
		}
	})

	t.Run("confirmed gone launcher recovers on explicit reset without prune context", func(t *testing.T) {
		h := newLogicalUnlockHost()
		h.launcherList = []proto.Launcher{
			{Name: "claude", Source: "zshrc", Agent: "claude"},
		}
		c := New(h)
		enableTestShellLaunchers(t, h, h.launcherList)
		putLaunchers(t, c,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
		)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})

		got := c.ResetLogicalPick(ctx, "assistant", false, "server", "server", "removed-gw", "claude", "claude", "removed-gw", func(string) (string, error) {
			return "claude", nil
		})
		if got.Launcher != "gw-new" || got.Runtime != "claude" || got.Channel != "gw-new" {
			t.Fatalf("ResetLogicalPick = %+v, want launcher=gw-new runtime=claude channel=gw-new", got)
		}
	})

	t.Run("cross-engine default never replaces deleted side segment launcher", func(t *testing.T) {
		h := newLogicalUnlockHost()
		h.launcherList = []proto.Launcher{
			{Name: "claude", Source: "zshrc", Agent: "claude"},
			{Name: "cx", Source: "zshrc", Agent: "codex"},
		}
		c := New(h)
		enableTestShellLaunchers(t, h, h.launcherList)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.cx", Model: "gpt-5"})

		got := c.ResetLogicalPick(withRemovedLauncherPrune(ctx), "assistant", false, "server", "server", "gw-old", "claude", "claude", "gw-old", func(l string) (string, error) {
			if l == "cx" {
				return "codex", nil
			}
			return "claude", nil
		})
		if got.Launcher != "gw-old" || got.Runtime != "claude" || got.Channel != "gw-old" {
			t.Fatalf("cross-engine ResetLogicalPick = %+v, want preserved fallback gw-old", got)
		}
	})

	t.Run("still-configured managed launcher stays explicit refusal even under prune context", func(t *testing.T) {
		h := newLogicalUnlockHost()
		c := New(h)
		putLaunchers(t, c,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-own", Agent: "claude", BaseURL: "https://own.example", APIKey: "sk-own", OwnService: proto.OwnServiceSkip}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
		)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})

		got := c.ResetLogicalPick(withRemovedLauncherPrune(ctx), "assistant", false, "server", "server", "gw-own", "claude", "claude", "gw-own", func(string) (string, error) {
			return "claude", nil
		})
		if got.Launcher != "gw-own" {
			t.Fatalf("configured managed launcher was unexpectedly replaced: %+v", got)
		}
	})

	t.Run("runtime adapter default never silently replaces deleted side segment launcher", func(t *testing.T) {
		h := newLogicalUnlockHost()
		h.launcherList = []proto.Launcher{
			{Name: "agy-new", Source: "agy", Agent: "agy", Assistant: true, SupervisionPolicy: true},
		}
		c := New(h)
		enableTestShellLaunchers(t, h, h.launcherList)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy-new", Model: "gemini-4-neon"})

		got := c.ResetLogicalPick(withRemovedLauncherPrune(ctx), "assistant", false, "server", "server", "agy-old", "agy|runtime:agy", "agy", "agy-old", func(string) (string, error) {
			return "agy|runtime:agy", nil
		})
		if got.Launcher != "agy-old" {
			t.Fatalf("runtime adapter default unexpectedly replaced agy-old: %+v", got)
		}
	})
}

func TestApplyLogicalSegmentDefaultFallsBackWhenSegmentLauncherDeleted(t *testing.T) {
	ctx := t.Context()
	s, f := profileFixture(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "cx", Agent: "codex", Source: "zshrc"},
	}
	f.mu.Unlock()
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "claude-sonnet-5-5"})

	checkEngine := func(l string) (string, error) {
		if l == "cx" {
			return "codex", nil
		}
		return "claude", nil
	}

	t.Run("same-engine default replaces deleted segment launcher on unpicked send", func(t *testing.T) {
		p := map[string]any{"text": "continue"}
		launcher, done, err := s.ApplyLogicalSegmentDefault(ctx, "assistant", "server", "side-logical", "server",
			"removed-gw", "claude", "claude", "removed-gw", "old-model", "high", "plan",
			"", "", false, p, checkEngine)
		if err != nil || !done || launcher != "gw-b" {
			t.Fatalf("got launcher=%q done=%v err=%v p=%v, want gw-b done=true", launcher, done, err, p)
		}
		if p["launcher"] != "gw-b" || p["model"] != "claude-sonnet-5-5" || p["permission_mode"] != "plan" {
			t.Fatalf("resolved params = %v, want launcher=gw-b model=claude-sonnet-5-5 permission_mode=plan", p)
		}
	})

	t.Run("cross-engine default never replaces deleted segment launcher", func(t *testing.T) {
		setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.cx", Model: "gpt-5"})
		t.Cleanup(func() {
			setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "claude-sonnet-5-5"})
		})
		p := map[string]any{"text": "continue"}
		launcher, done, err := s.ApplyLogicalSegmentDefault(ctx, "assistant", "server", "side-logical", "server",
			"removed-gw", "claude", "claude", "removed-gw", "old-model", "high", "",
			"", "", false, p, checkEngine)
		if err != nil || done || launcher != "removed-gw" || p["launcher"] != "removed-gw" {
			t.Fatalf("cross-engine fallback unexpectedly dropped removed-gw: launcher=%q done=%v err=%v p=%v", launcher, done, err, p)
		}
	})

	t.Run("existing managed launcher stays inherited for explicit refusal", func(t *testing.T) {
		p := map[string]any{"text": "continue"}
		launcher, done, err := s.ApplyLogicalSegmentDefault(ctx, "assistant", "server", "side-own", "server",
			"gw-key", "claude", "claude", "gw-key", "old-model", "", "",
			"", "", false, p, checkEngine)
		if err != nil || done || launcher != "gw-key" || p["launcher"] != "gw-key" {
			t.Fatalf("configured managed launcher was not kept: launcher=%q done=%v err=%v p=%v", launcher, done, err, p)
		}
	})

	t.Run("explicit asked model with gone segment launcher falls back launcher to same-engine default", func(t *testing.T) {
		p := map[string]any{"text": "continue", "model": "claude-opus-5-5"}
		launcher, done, err := s.ApplyLogicalSegmentDefault(ctx, "assistant", "server", "side-logical", "server",
			"removed-gw", "claude", "claude", "removed-gw", "old-model", "high", "",
			"", "claude-opus-5-5", false, p, checkEngine)
		if err != nil || done || launcher != "gw-b" || p["launcher"] != "gw-b" {
			t.Fatalf("asked model fallback got launcher=%q done=%v err=%v p=%v, want launcher=gw-b done=false", launcher, done, err, p)
		}
	})
}

type logicalPruneStore struct {
	*platformtest.MemStore
	rows []db.LogicalConversation
}

func (s *logicalPruneStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return s.rows, nil
}

type logicalPruneHost struct {
	*logicalUnlockHost
	store        *logicalPruneStore
	c            *Component
	follows      map[string]bool
	engineOf     func(string) (string, error)
	writes       map[string][]ModelPick
	beforeUpdate func(session string)
}

func (h *logicalPruneHost) Store() platform.Store { return h.store }

func (h *logicalPruneHost) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	byKey := make(map[[2]string]*db.LogicalConversation, len(h.store.rows))
	for i := range h.store.rows {
		lc := &h.store.rows[i]
		byKey[[2]string{lc.MachineID, lc.SessionID}] = lc
	}
	return h.store.rows, byKey, nil
}

func (h *logicalPruneHost) LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	if h.beforeUpdate != nil {
		h.beforeUpdate(session)
	}
	for i := range h.store.rows {
		lc := &h.store.rows[i]
		if lc.SessionID != session {
			continue
		}
		a, ok := lc.Active()
		if !ok || a.Ordinal == 1 {
			return false, nil
		}
		route := lc.Route(a.ID)
		old := ModelPick{MachineID: lc.MachineID, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, Runtime: route.Runtime, Channel: route.Channel}
		next, changed := change(old, true)
		if !changed {
			return true, nil
		}
		if next == nil {
			follows := h.follows[session]
			r := h.c.ResetLogicalPick(ctx, "assistant", follows, lc.MachineID, a.MachineID, a.Launcher, a.Engine, route.Runtime, route.Channel, h.engineOf)
			if RemovedLauncherPrune(ctx) && !follows && r.Launcher == a.Launcher {
				return true, nil
			}
			next = &r
		}
		for j := range lc.Segments {
			if lc.Segments[j].ID == a.ID {
				lc.Segments[j].Launcher = next.Launcher
				lc.Segments[j].Model = next.Model
				lc.Segments[j].Effort = next.Effort
			}
		}
		lc.Routes[a.ID] = db.SegmentRoute{Runtime: next.Runtime, Channel: next.Channel}
		h.writes[session] = append(h.writes[session], *next)
		return true, nil
	}
	return false, nil
}

func TestPruneRemovedLauncherPicksLogicalSideSegment(t *testing.T) {
	ctx := t.Context()

	t.Run("same-engine default migrates ordinal>1 non-default side segment and clears pin", func(t *testing.T) {
		conv := switchedLogicalConversation("server", "side-logical", "gw-old", "claude", "claude", "gw-old", "m-old", "high")
		st := &logicalPruneStore{MemStore: &platformtest.MemStore{}, rows: []db.LogicalConversation{*conv}}
		h := &logicalPruneHost{
			logicalUnlockHost: newLogicalUnlockHost(),
			store:             st,
			follows:           map[string]bool{"side-logical": false},
			engineOf:          func(string) (string, error) { return "claude", nil },
			writes:            map[string][]ModelPick{},
		}
		c := New(h)
		h.c = c
		putLaunchers(t, c,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
		)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})
		if err := c.SetConversationPin(ctx, "side-logical", ModelPick{MachineID: "server", Launcher: "gw-old"}, true); err != nil {
			t.Fatal(err)
		}

		pruned := c.pruneRemovedLauncherPicks(ctx, func(_, launcher string) bool { return launcher == "gw-old" })
		if pruned != 1 {
			t.Fatalf("pruned = %d, want 1", pruned)
		}
		a, _ := st.rows[0].Active()
		if a.Launcher != "gw-new" || a.Model != "" || a.Effort != "" {
			t.Fatalf("active segment = %+v, want launcher=gw-new model='' effort=''", a)
		}
		if route := st.rows[0].Route(a.ID); route.Runtime != "claude" || route.Channel != "gw-new" {
			t.Fatalf("active segment route = %+v, want runtime=claude channel=gw-new", route)
		}
		if c.ConversationPinned(ctx, "server", "side-logical") {
			t.Fatal("pin on pruned logical side segment was not cleared")
		}
	})

	t.Run("cross-engine default never writes deleted launcher back to segment", func(t *testing.T) {
		conv := switchedLogicalConversation("server", "side-logical", "gw-old", "claude", "claude", "gw-old", "m-old", "high")
		st := &logicalPruneStore{MemStore: &platformtest.MemStore{}, rows: []db.LogicalConversation{*conv}}
		h := &logicalPruneHost{
			logicalUnlockHost: newLogicalUnlockHost(),
			store:             st,
			follows:           map[string]bool{"side-logical": false},
			engineOf: func(l string) (string, error) {
				if l == "cx" {
					return "codex", nil
				}
				return "claude", nil
			},
			writes: map[string][]ModelPick{},
		}
		h.launcherList = []proto.Launcher{{Name: "cx", Source: "zshrc", Agent: "codex"}}
		c := New(h)
		h.c = c
		if err := st.PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{"server": h.launcherList}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
			Version:     discoveredOptInVersion,
			Initialized: true,
			Enabled:     []discoveredOptInEntry{{Machine: "server", Source: "zshrc", Launcher: "cx", Enabled: true}},
		}); err != nil {
			t.Fatal(err)
		}
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.cx", Model: "gpt-5"})

		c.pruneRemovedLauncherPicks(ctx, func(_, launcher string) bool { return launcher == "gw-old" })
		if len(h.writes["side-logical"]) != 0 {
			t.Fatalf("unexpected SetConversationPick writes with deleted launcher: %+v", h.writes["side-logical"])
		}
	})

	t.Run("concurrently replaced logical segment pick is not overwritten", func(t *testing.T) {
		conv := switchedLogicalConversation("server", "side-race", "gw-old", "claude", "claude", "gw-old", "m-old", "high")
		st := &logicalPruneStore{MemStore: &platformtest.MemStore{}, rows: []db.LogicalConversation{*conv}}
		h := &logicalPruneHost{
			logicalUnlockHost: newLogicalUnlockHost(),
			store:             st,
			follows:           map[string]bool{"side-race": false},
			engineOf:          func(string) (string, error) { return "claude", nil },
			writes:            map[string][]ModelPick{},
		}
		replaced := false
		h.beforeUpdate = func(session string) {
			if session == "side-race" && !replaced {
				replaced = true
				st.rows[0].Segments[1].Launcher = "gw-new"
				st.rows[0].Segments[1].Model = "claude-opus-5-5"
			}
		}
		c := New(h)
		h.c = c
		if err := c.SetConversationPin(ctx, "side-race", ModelPick{MachineID: "server", Launcher: "gw-new"}, true); err != nil {
			t.Fatal(err)
		}

		pruned := c.pruneRemovedLauncherPicks(ctx, func(_, launcher string) bool { return launcher == "gw-old" })
		if pruned != 0 {
			t.Fatalf("pruned = %d, want 0", pruned)
		}
		if len(h.writes["side-race"]) != 0 {
			t.Fatalf("concurrent replacement was overwritten: %+v", h.writes["side-race"])
		}
		a, _ := st.rows[0].Active()
		if a.Launcher != "gw-new" || a.Model != "claude-opus-5-5" {
			t.Fatalf("active segment = %+v, want gw-new/claude-opus-5-5", a)
		}
		if !c.ConversationPinned(ctx, "server", "side-race") {
			t.Fatal("pin on concurrently replaced logical segment was erroneously dropped")
		}
	})
}

func TestDeletingChannelPrunesRetiredAliasNames(t *testing.T) {
	f := newFakeHub().withMachine()
	st := &revMemStore{MemStore: &platformtest.MemStore{}}
	s := newServiceOnM8(t, f, st)
	s.host = dirLeadHost{Host: s.host, leads: map[string]bool{"lead-retired": true, "lead-keep": true}}
	ctx := t.Context()

	// Persist two channels: "corp" has an active Anthropic endpoint ("corp-claude") plus a retired Codex alias
	// ("corp-codex-legacy") retained in AliasNames after its OpenAI endpoint was removed, and a retired alias
	// ("shared-alias") that was later reused by surviving channel "keep".
	now := time.Now().UTC()
	catalog := []StoredChannel{
		{
			Name:      "corp",
			BaseURL:   "https://corp.example",
			Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			AliasNames: []ChannelAliasName{
				{Runtime: "claude", Name: "corp-claude"},
				{Runtime: "codex", Name: "corp-codex-legacy"},
				{Runtime: "omp", Name: "shared-alias"},
			},
			Created: now,
			Updated: now,
		},
		{
			Name:      "keep",
			BaseURL:   "https://keep.example",
			Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			AliasNames: []ChannelAliasName{
				{Runtime: "claude", Name: "shared-alias"},
			},
			Created: now,
			Updated: now,
		},
	}
	if err := st.PutSetting(ctx, ExecChannelsKey, catalog); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-active", &ModelPick{MachineID: "server", Launcher: "corp-claude", Model: "m1", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-retired", &ModelPick{MachineID: "server", Launcher: "corp-codex-legacy", Model: "m2", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-reused", &ModelPick{MachineID: "server", Launcher: "shared-alias", Model: "m3", At: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writeDirectionPin(ctx, "lead-retired", &assistantwire.ModelDirectionPin{DirectionID: "lead-retired", Provider: "launcher.corp-codex-legacy", Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writeDirectionPin(ctx, "lead-keep", &assistantwire.ModelDirectionPin{DirectionID: "lead-keep", Provider: "launcher.shared-alias", Model: "m3"}); err != nil {
		t.Fatal(err)
	}

	if err := s.deleteChannel(ctx, "corp", nil); err != nil {
		t.Fatalf("deleteChannel(corp): %v", err)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-active"); ok {
		t.Fatalf("active channel alias pick was not pruned: %+v", p)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-retired"); ok {
		t.Fatalf("retired channel alias pick was not pruned: %+v", p)
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-retired"); ok {
		t.Fatalf("direction pin on retired channel alias was not pruned: %+v", pin)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-reused"); !ok || p.Launcher != "shared-alias" {
		t.Fatalf("surviving channel alias pick was erroneously pruned: %+v ok=%v", p, ok)
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-keep"); !ok || pin.Provider != "launcher.shared-alias" {
		t.Fatalf("surviving channel direction pin was erroneously pruned: %+v ok=%v", pin, ok)
	}
}

func TestPruneRemovedLauncherPicksSkipsConcurrentlyReplacedPick(t *testing.T) {
	s, f := pickFixtureM8(t)
	ctx := t.Context()
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
	)
	f.setSessions("server",
		proto.Session{SessionID: "side-race", Assistant: true, Agent: "claude", Launcher: "gw-old"},
		proto.Session{SessionID: "side-stale", Assistant: true, Agent: "claude", Launcher: "gw-old"},
	)
	now := time.Now().UTC()
	if err := s.SetModelPick(ctx, "side-race", &ModelPick{MachineID: "server", Launcher: "gw-old", Model: "m-old", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConversationPin(ctx, "side-race", ModelPick{MachineID: "server", Launcher: "gw-old"}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-stale", &ModelPick{MachineID: "server", Launcher: "gw-old", Model: "m-old", At: now}); err != nil {
		t.Fatal(err)
	}

	// Simulate a concurrent owner update to gw-new after pruneRemovedLauncherPicks snapshots the book,
	// before pruneConversationPick acquires the write lock.
	swapped := false
	pruned := s.pruneRemovedLauncherPicks(ctx, func(_, launcher string) bool {
		if launcher != "gw-old" {
			return false
		}
		if !swapped {
			swapped = true
			if err := s.SetModelPick(ctx, "side-race", &ModelPick{MachineID: "server", Launcher: "gw-new", Model: "m-new", At: time.Now().UTC()}); err != nil {
				t.Errorf("concurrent SetModelPick: %v", err)
			}
		}
		return true
	})
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1 (only side-stale)", pruned)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-race"); !ok || p.Launcher != "gw-new" || p.Model != "m-new" {
		t.Fatalf("concurrently replaced pick was overwritten: %+v ok=%v", p, ok)
	}
	if !s.ConversationPinned(ctx, "server", "side-race") {
		t.Fatal("pin on concurrently replaced pick was erroneously dropped")
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-stale"); ok {
		t.Fatalf("stale pick was not pruned: %+v", p)
	}
}

type racingRevMemStore struct {
	*revMemStore
	onCompare func()
}

func (s *racingRevMemStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if s.onCompare != nil {
		cb := s.onCompare
		s.onCompare = nil
		cb()
	}
	return s.revMemStore.CompareSettingsRevisions(ctx, expected, values)
}

func TestPruneDirectionPinsSkipsConcurrentlyReplacedPin(t *testing.T) {
	f := newFakeHub().withMachine()
	base := &revMemStore{MemStore: &platformtest.MemStore{}}
	st := &racingRevMemStore{revMemStore: base}
	s := newServiceOnM8(t, f, st)
	s.host = dirLeadHost{Host: s.host, leads: map[string]bool{"lead-race": true, "lead-stale": true}}
	ctx := t.Context()

	if _, err := s.writeDirectionPin(ctx, "lead-race", &assistantwire.ModelDirectionPin{DirectionID: "lead-race", Provider: "launcher.gw-old", Model: "m-old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writeDirectionPin(ctx, "lead-stale", &assistantwire.ModelDirectionPin{DirectionID: "lead-stale", Provider: "launcher.gw-old", Model: "m-old"}); err != nil {
		t.Fatal(err)
	}

	// Simulate a concurrent direction-pin update to gw-new right before the pruner's first CAS write.
	st.onCompare = func() {
		if _, err := s.writeDirectionPin(ctx, "lead-race", &assistantwire.ModelDirectionPin{DirectionID: "lead-race", Provider: "launcher.gw-new", Model: "m-new"}); err != nil {
			t.Errorf("concurrent writeDirectionPin: %v", err)
		}
	}

	s.pruneDirectionPinsForLauncher(ctx, func(_, launcher string) bool { return launcher == "gw-old" })

	if pin, ok := s.DirectionModelPin(ctx, "lead-race"); !ok || pin.Provider != "launcher.gw-new" || pin.Model != "m-new" {
		t.Fatalf("concurrently replaced direction pin was overwritten: %+v ok=%v", pin, ok)
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-stale"); ok {
		t.Fatalf("stale direction pin was not pruned after retry: %+v", pin)
	}
}
