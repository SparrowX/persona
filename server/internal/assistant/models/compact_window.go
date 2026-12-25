package models

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// compactWindowBook holds per-conversation, per-model main_compact_window overrides in memory.
// m is replaced on write, never mutated in place, so readers never block on database writes.
type compactWindowBook struct {
	mu     sync.Mutex
	write  sync.Mutex
	loaded bool
	m      map[string]maincompact.ConversationOverrides
}

type compactWindowResponse struct {
	OK             bool   `json:"ok,omitempty"`
	Override       *int   `json:"override"`
	Global         int    `json:"global"`
	InheritsGlobal bool   `json:"inherits_global"`
	Supported      bool   `json:"supported"`
	Launcher       string `json:"launcher,omitempty"`
	Model          string `json:"model,omitempty"`
}

func (c *Component) compactWindowsLocked(ctx context.Context) bool {
	b := &c.compactWindows
	if b.loaded {
		return true
	}
	m := map[string]maincompact.ConversationOverrides{}
	if st := c.host.Store(); st != nil {
		if _, err := st.Setting(ctx, maincompact.OverridesSettingKey, &m); err != nil {
			c.host.Logf("load compact window overrides: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]maincompact.ConversationOverrides{}
	}
	b.m, b.loaded = m, true
	return true
}

// CompactWindowOverride returns the saved override for (sid, launcher, model), or nil when absent or unreadable.
func (c *Component) CompactWindowOverride(ctx context.Context, sid, launcher, model string) *int {
	if sid == "" {
		return nil
	}
	b := &c.compactWindows
	b.mu.Lock()
	defer b.mu.Unlock()
	if !c.compactWindowsLocked(ctx) {
		return nil
	}
	return maincompact.LookupOverride(b.m, sid, launcher, model)
}

// SetCompactWindowOverride persists an explicit override (0 or 100_000..10_000_000) or clears it (nil)
// for conversation sid and (launcher, model).
func (c *Component) SetCompactWindowOverride(ctx context.Context, sid, machine, launcher, model string, window *int) error {
	st := c.host.Store()
	if st == nil {
		return i18n.Err("assistant-models.err_no_database")
	}
	b := &c.compactWindows
	b.write.Lock()
	defer b.write.Unlock()
	b.mu.Lock()
	if !c.compactWindowsLocked(ctx) {
		b.mu.Unlock()
		return i18n.Err("assistant-model_pick.err_unreadable")
	}
	cur := b.m
	b.mu.Unlock()
	next, changed, err := maincompact.SetOverride(cur, sid, machine, launcher, model, window, time.Now().UTC(), c.host.Settings(ctx).main)
	if err != nil {
		return RefusePick(http.StatusBadRequest, err)
	}
	if !changed {
		return nil
	}
	if err := st.PutSetting(ctx, maincompact.OverridesSettingKey, next); err != nil {
		return err
	}
	b.mu.Lock()
	b.m = next
	b.mu.Unlock()
	return nil
}

// InheritCompactWindowOverrides copies per-model compact-window overrides from fromSID to toSID
// during conversation handoff / replacement without overwriting existing entries on toSID.
func (c *Component) InheritCompactWindowOverrides(ctx context.Context, fromSID, toSID string) error {
	if fromSID == "" || toSID == "" || fromSID == toSID {
		return nil
	}
	st := c.host.Store()
	if st == nil {
		return nil
	}
	b := &c.compactWindows
	b.write.Lock()
	defer b.write.Unlock()
	b.mu.Lock()
	if !c.compactWindowsLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	cur := b.m
	b.mu.Unlock()
	next, changed := maincompact.InheritOverrides(cur, fromSID, toSID, "", time.Now().UTC(), c.host.Settings(ctx).main)
	if !changed {
		return nil
	}
	if err := st.PutSetting(ctx, maincompact.OverridesSettingKey, next); err != nil {
		return err
	}
	b.mu.Lock()
	b.m = next
	b.mu.Unlock()
	return nil
}

// activeCompactTarget resolves the effective (launcher, model) for conversation sid on machine,
// preferring explicit params when supplied and otherwise reading the conversation's active pick
// (including logical switched segments), session row, managed launcher default, or main default.
// Folded effort wire IDs (such as model_suffix channels) are canonicalized to their base model ID.
func (c *Component) activeCompactTarget(ctx context.Context, machine, sid, paramLauncher, paramModel string) (string, string) {
	launcher := strings.TrimSpace(paramLauncher)
	model := strings.TrimSpace(paramModel)
	if launcher != "" && model != "" {
		return launcher, c.canonicalCompactModel(ctx, launcher, model)
	}
	var (
		pick    ModelPick
		hasPick bool
		row     proto.Session
		hasRow  bool
	)
	if sid != "" {
		pick, hasPick = c.ModelPickOf(ctx, machine, sid)
		row, hasRow = c.host.Session(ctx, machine, sid)
	}
	cfg := c.host.Settings(ctx)
	isMain := sid != "" && cfg.main != "" && cfg.main == sid

	if launcher == "" {
		switch {
		case hasPick && strings.TrimSpace(pick.Launcher) != "":
			launcher = strings.TrimSpace(pick.Launcher)
		case hasRow && strings.TrimSpace(row.Launcher) != "":
			launcher = strings.TrimSpace(row.Launcher)
		case isMain:
			if b, err := c.ResolveModel(ctx, PurposeMain); err == nil {
				if l, ok := strings.CutPrefix(b.Provider, "launcher."); ok && strings.TrimSpace(l) != "" {
					launcher = strings.TrimSpace(l)
				}
			}
			if launcher == "" {
				launcher = strings.TrimSpace(cfg.launcher)
			}
		}
	}
	if model == "" {
		if hasPick && (launcher == "" || pick.Launcher == launcher) && strings.TrimSpace(pick.Model) != "" {
			model = strings.TrimSpace(pick.Model)
		} else if hasRow && (launcher == "" || row.Launcher == "" || row.Launcher == launcher) {
			m := row.Model
			if row.RequestedModel != nil {
				m = *row.RequestedModel
			}
			if proto.ValidModelID(m) {
				model = strings.TrimSpace(m)
			}
		}
	}
	if model == "" && launcher != "" {
		execMachine := c.host.LogicalExecutionMachine(ctx, machine, sid)
		if m, managed := c.ManagedOn(ctx, execMachine, launcher); managed && strings.TrimSpace(m.Model) != "" {
			model = strings.TrimSpace(m.Model)
		} else if isMain {
			if b, err := c.ResolveModel(ctx, PurposeMain); err == nil &&
				strings.TrimPrefix(b.Provider, "launcher.") == launcher &&
				strings.TrimSpace(b.Model) != "" {
				model = strings.TrimSpace(b.Model)
			}
		}
	}
	return launcher, c.canonicalCompactModel(ctx, launcher, model)
}

func (c *Component) canonicalCompactModel(ctx context.Context, launcher, model string) string {
	launcher = strings.TrimSpace(launcher)
	model = strings.TrimSpace(model)
	if launcher == "" || model == "" {
		return model
	}
	d := c.execDeclStored(ctx)
	spec, ok := d.specOfLauncher(launcher, model, "")
	if !ok {
		return model
	}
	v := d.Judge(spec, "")
	if canonical := strings.TrimSpace(v.Spec.Model); canonical != "" {
		return canonical
	}
	if strings.EqualFold(model, "default") {
		return ""
	}
	return model
}

func execCanonicalModel(p map[string]any) string {
	switch turn := p["exec"].(type) {
	case proto.ExecTurn:
		return strings.TrimSpace(turn.Spec.Model)
	case *proto.ExecTurn:
		if turn != nil {
			return strings.TrimSpace(turn.Spec.Model)
		}
	case map[string]any:
		if spec, ok := turn["spec"].(map[string]any); ok {
			if m, ok := spec["model"].(string); ok {
				return strings.TrimSpace(m)
			}
		}
	}
	return ""
}

// SupportsCompactWindowCap reports whether launcher on machine supports per-send main_compact_window
// capping on the node (matching node/sessionexec/assistant.CanCapMainCompactWindow: managed Claude Code
// and Codex launchers, plus unmanaged native Claude Code launchers). AGY, runtimes, unmanaged Codex,
// API-only launchers, and external adapters return false.
func (c *Component) SupportsCompactWindowCap(ctx context.Context, machine, sid, launcher string) bool {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" || proto.IsExternalLauncher(launcher) {
		return false
	}
	execMachine := c.host.LogicalExecutionMachine(ctx, machine, sid)
	if m, managed := c.ManagedOn(ctx, execMachine, launcher); managed {
		if m.Kind == "api" {
			return false
		}
		agent := m.AgentType()
		return agent == "claude" || agent == "codex"
	}
	if c.LauncherRuntimeSource(ctx, execMachine, launcher) != "" {
		return false
	}
	if sid != "" {
		if row, ok := c.host.Session(ctx, machine, sid); ok && row.SourceKind == proto.SourceRuntime {
			return false
		}
	}
	return c.LauncherAgent(WithUnhidden(ctx, launcher), execMachine, launcher) == "claude"
}

// ResolvedCompactWindow returns the explicit per-conversation compact-window override for
// (machine, sid)'s active (launcher, model), or (0, false) when the conversation inherits
// the global setting.
func (c *Component) ResolvedCompactWindow(ctx context.Context, machine, sid string) (int, bool) {
	if sid == "" {
		return 0, false
	}
	launcher, model := c.activeCompactTarget(ctx, machine, sid, "", "")
	if ov := c.CompactWindowOverride(ctx, sid, launcher, model); ov != nil {
		return *ov, true
	}
	return 0, false
}

// PutMainCompactWindow is the single Hub resolution path for p["main_compact_window"].
// It resolves any per-conversation override for the active (launcher, model) first, then falls back
// to global for tracked conversations (main, leaders, public spaces), and always overwrites or
// deletes caller-supplied values so the Hub remains authoritative.
func (c *Component) PutMainCompactWindow(ctx context.Context, global int, machine, sid string, p map[string]any, tracked bool) {
	var override *int
	if sid != "" {
		pLauncher, _ := p["launcher"].(string)
		pModel := execCanonicalModel(p)
		if pModel == "" {
			pModel, _ = p["model"].(string)
		}
		launcher, model := c.activeCompactTarget(ctx, machine, sid, pLauncher, pModel)
		override = c.CompactWindowOverride(ctx, sid, launcher, model)
	}
	maincompact.ApplyWindow(p, override, global, tracked)
}

func (c *Component) compactWindowRoutes() {
	c.host.Handle("GET /api/v1/assistant/conversations/{id}/compact-window", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validSessionID(id) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_invalid_id"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		machine := c.host.ConversationMachine(ctx, id, strings.TrimSpace(r.URL.Query().Get("machine_id")))
		if _, ok := c.host.Device(ctx, machine); !ok {
			apierr.Write(w, http.StatusNotFound, ErrUnknownMachine)
			return
		}
		if !c.KeepsPickOn(ctx, id, machine) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_not_assistant"))
			return
		}
		qLauncher := strings.TrimSpace(r.URL.Query().Get("launcher"))
		qModel := strings.TrimSpace(r.URL.Query().Get("model"))
		if err := CheckModelID(qModel); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		launcher, model := c.activeCompactTarget(ctx, machine, id, qLauncher, qModel)
		cfg := c.host.Settings(ctx)
		apierr.WriteJSON(w, compactWindowResponse{
			Override:       c.CompactWindowOverride(ctx, id, launcher, model),
			Global:         cfg.MainCompactWindow(),
			InheritsGlobal: cfg.CompactTracked(machine, id),
			Supported:      c.SupportsCompactWindowCap(ctx, machine, id, launcher),
			Launcher:       launcher,
			Model:          model,
		})
	})

	c.host.Handle("PUT /api/v1/assistant/conversations/{id}/compact-window", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		id := r.PathValue("id")
		if !validSessionID(id) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_invalid_id"))
			return
		}
		var in struct {
			MachineID string `json:"machine_id"`
			Launcher  string `json:"launcher"`
			Model     string `json:"model"`
			Override  *int   `json:"override"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if in.Override != nil && !maincompact.ValidWindow(*in.Override) {
			apierr.Write(w, http.StatusBadRequest, maincompact.ErrInvalidWindow)
			return
		}
		in.Launcher = strings.TrimSpace(in.Launcher)
		in.Model = strings.TrimSpace(in.Model)
		if err := CheckModelID(in.Model); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		machine := c.host.ConversationMachine(ctx, id, strings.TrimSpace(in.MachineID))
		if _, ok := c.host.Device(ctx, machine); !ok {
			apierr.Write(w, http.StatusNotFound, ErrUnknownMachine)
			return
		}
		if !c.KeepsPickOn(ctx, id, machine) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_not_assistant"))
			return
		}
		launcher, model := c.activeCompactTarget(ctx, machine, id, in.Launcher, in.Model)
		supported := c.SupportsCompactWindowCap(ctx, machine, id, launcher)
		if in.Override != nil && !supported {
			apierr.Write(w, http.StatusBadRequest, errors.New("compact window override is not supported for this launcher"))
			return
		}
		if err := c.SetCompactWindowOverride(ctx, id, machine, launcher, model, in.Override); err != nil {
			var pe *PickError
			if errors.As(err, &pe) {
				apierr.Write(w, pe.Status, pe.Err)
			} else {
				apierr.Write(w, http.StatusInternalServerError, err)
			}
			return
		}
		cfg := c.host.Settings(ctx)
		apierr.WriteJSON(w, compactWindowResponse{
			OK:             true,
			Override:       c.CompactWindowOverride(ctx, id, launcher, model),
			Global:         cfg.MainCompactWindow(),
			InheritsGlobal: cfg.CompactTracked(machine, id),
			Supported:      supported,
			Launcher:       launcher,
			Model:          model,
		})
	})

	c.host.Handle("DELETE /api/v1/assistant/conversations/{id}/compact-window", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		id := r.PathValue("id")
		if !validSessionID(id) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_invalid_id"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		machine := c.host.ConversationMachine(ctx, id, strings.TrimSpace(r.URL.Query().Get("machine_id")))
		if _, ok := c.host.Device(ctx, machine); !ok {
			apierr.Write(w, http.StatusNotFound, ErrUnknownMachine)
			return
		}
		if !c.KeepsPickOn(ctx, id, machine) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_not_assistant"))
			return
		}
		qLauncher := strings.TrimSpace(r.URL.Query().Get("launcher"))
		qModel := strings.TrimSpace(r.URL.Query().Get("model"))
		if err := CheckModelID(qModel); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		launcher, model := c.activeCompactTarget(ctx, machine, id, qLauncher, qModel)
		if err := c.SetCompactWindowOverride(ctx, id, machine, launcher, model, nil); err != nil {
			var pe *PickError
			if errors.As(err, &pe) {
				apierr.Write(w, pe.Status, pe.Err)
			} else {
				apierr.Write(w, http.StatusInternalServerError, err)
			}
			return
		}
		cfg := c.host.Settings(ctx)
		apierr.WriteJSON(w, compactWindowResponse{
			OK:             true,
			Override:       nil,
			Global:         cfg.MainCompactWindow(),
			InheritsGlobal: cfg.CompactTracked(machine, id),
			Supported:      c.SupportsCompactWindowCap(ctx, machine, id, launcher),
			Launcher:       launcher,
			Model:          model,
		})
	})
}
