package extmgr

import (
	"cmp"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
)

// inboxAgentPrefixes returns the active trigger prefixes configured on enabled connector extensions
// that declare /agent trigger configuration (agent_prefix, agent_prefix_aliases, agent_prefix_routes,
// and agent_model_aliases when Agent prefix triggering is enabled).
//
// When no matching extension is installed/enabled or its Agent trigger is off, it returns (nil, false),
// preserving default "/agent" blocking. When extension state cannot be loaded or parsed, it returns
// (nil, true) so callers fail closed.
func (h *Manager) inboxAgentPrefixes() (prefixes []string, unreadable bool) {
	if h == nil {
		return nil, false
	}
	if h.extensions == nil || h.extensions.reg == nil {
		if _, hasStore := h.store.(extension.Store); hasStore {
			return nil, true
		}
		return nil, false
	}
	if h.extensions.loadFailed.Load() {
		return nil, true
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range h.extensions.reg.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" || !isAgentPrefixExtension(p) {
			continue
		}
		var saved, effective json.RawMessage
		if c, ok := p.Legacy.(ExtensionConfig); ok {
			saved = c.Config
			if p.Schema != nil {
				effective = p.Schema.Effective(saved)
			} else {
				effective = saved
			}
		} else {
			saved = h.extensions.reg.SavedConfig(p)
			effective = h.extensions.reg.Config(p)
		}
		parsed, active, err := assistantwire.ParseAgentPrefixConfig(saved, effective)
		if err != nil {
			return nil, true
		}
		if !active {
			continue
		}
		for _, prefix := range parsed {
			key := strings.ToLower(prefix)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, prefix)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(out[i]), utf8.RuneCountInString(out[j])
		if ri != rj {
			return ri > rj
		}
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return cmp.Compare(out[i], out[j]) < 0
	})
	return out, false
}

// isAgentPrefixExtension reports whether p participates in /agent trigger prefix protection:
// either any connector extension declaring the standard agent (boolean) + agent_prefix (string)
// configuration schema, or a legacy Lark connector/API/messaging extension.
func isAgentPrefixExtension(p *extension.Extension) bool {
	if p == nil {
		return false
	}
	m := p.Full
	if m == nil {
		m = p.Manifest
	}
	if m == nil {
		return false
	}
	if len(m.Items("connectors")) > 0 && declaresAgentPrefixSchema(p.Schema, m.Configuration) {
		return true
	}
	if slices.Contains(m.Items("connectors"), connector.Lark) {
		return true
	}
	for _, api := range m.APIs() {
		if api.Prefix == connector.Lark {
			return true
		}
	}
	for _, ms := range m.Messaging() {
		if ms.ID == connector.Lark {
			return true
		}
	}
	return false
}

func declaresAgentPrefixSchema(schema *extension.Schema, rawConfig json.RawMessage) bool {
	if schema == nil && len(rawConfig) > 0 {
		if parsed, err := extension.ParseSchema(rawConfig); err == nil {
			schema = parsed
		}
	}
	if schema == nil {
		return false
	}
	var hasAgent, hasPrefix bool
	for _, f := range schema.Fields {
		switch f.Name {
		case "agent":
			if f.Type == "boolean" {
				hasAgent = true
			}
		case "agent_prefix":
			if f.Type == "string" {
				hasPrefix = true
			}
		}
	}
	return hasAgent && hasPrefix
}
