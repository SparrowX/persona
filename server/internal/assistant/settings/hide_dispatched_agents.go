package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// HideDispatchedAgentsStore is the narrow display-settings dependency needed by persona_settings for
// agents.hide_dispatched_agents (implemented by *agentprefs.Component).
type HideDispatchedAgentsStore interface {
	ReadDisplay(context.Context) (assistantwire.AgentsDisplay, error)
	SetHideDispatchedAgents(context.Context, bool) error
}

// HideDispatchedAgentsGet reads the effective agents.hide_dispatched_agents display setting.
func HideDispatchedAgentsGet[P HideDispatchedAgentsStore](prefs func() P) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		d, err := prefs().ReadDisplay(ctx)
		if err != nil {
			return "", err
		}
		return strconv.FormatBool(d.HideDispatchedAgents), nil
	}
}

// HideDispatchedAgentsSet prepares a change to agents.hide_dispatched_agents for persona_settings.
func HideDispatchedAgentsSet[P HideDispatchedAgentsStore, C any](
	prefs func() P,
	adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error),
) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		var next *bool
		if json.Unmarshal(raw, &next) != nil || next == nil {
			return adapt("", nil, nil, errors.New("value must be true or false"))
		}
		cur, err := prefs().ReadDisplay(ctx)
		if err != nil {
			return adapt("", nil, nil, err)
		}
		before, after := cur.HideDispatchedAgents, *next
		if before == after {
			return adapt(HideDispatchedAgentsKey+" is unchanged", nil, nil, nil)
		}
		word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
		applied := fmt.Sprintf("%s is %v; conversation-dispatched Agents stay attached under their owning conversations and tasks.", HideDispatchedAgentsKey, after)
		return adapt("", func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_hide_dispatched_agents", i18n.Args{
				"before": i18n.T(l, word[before]),
				"after":  i18n.T(l, word[after]),
			})
		}, func(ctx context.Context) (string, error) {
			if err := prefs().SetHideDispatchedAgents(ctx, after); err != nil {
				return "", err
			}
			return applied, nil
		}, nil)
	}
}
