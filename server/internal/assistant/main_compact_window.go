package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/i18n"
)

const defaultMainCompactWindow = maincompact.DefaultWindow

func validMainCompactWindow(w int) bool { return maincompact.ValidWindow(w) }

func mainCompactWindowOf(v Settings) int { return maincompact.GlobalWindow(v.MainCompactWindow) }

func putMainCompactWindow(ctx context.Context, s *Service, cfg Settings, machine, sid string, p map[string]any, tracked bool) {
	s.models().PutMainCompactWindow(ctx, mainCompactWindowOf(cfg), machine, sid, p, tracked)
}

func (s *Service) setMainCompactWindow(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var n *int // null is refused, not read as 0: that would turn the cap off
	if err := json.Unmarshal(v, &n); err != nil || n == nil || !validMainCompactWindow(*n) {
		return nil, maincompact.ErrInvalidWindow
	}
	w := *n
	before := mainCompactWindowOf(s.settings(ctx))
	if w == before {
		return &ownChange{summary: "assistant.main_compact_window is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	label := func(l i18n.Lang, w int) string {
		if w == 0 {
			return i18n.T(l, "assistant-settings_tool.main_compact_window_launcher")
		}
		return i18n.T(l, "assistant-settings_tool.main_compact_window_tokens", i18n.Args{"tokens": i18n.TokenCount(int64(w))})
	}
	savedMsg := fmt.Sprintf("assistant.main_compact_window is %d from the next message of the main conversation, and of each leader conversation, while it is idle.", w)
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_main_compact_window", i18n.Args{"before": label(l, before), "after": label(l, w)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MainCompactWindow = &w; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return savedMsg, nil
		},
		reversible: s.settingsReversible(ctx, before, w, func(v Settings) any { return v.MainCompactWindow },
			func(v *Settings) error { v.MainCompactWindow = &w; return nil }, savedMsg, nil),
	}, nil
}
