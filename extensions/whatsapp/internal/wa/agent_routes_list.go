package wa

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Local read-only route list query command (agent_routes_list_prefix), matching the existing
// Feishu extension's /agent behavior: owner-only, exact no-arg match, replies locally without
// starting any model session, and omits directories, hostnames, machine IDs, and credentials.

const (
	agentRoutesListHeader = "当前生效的 Agent 路由配置："
	routeQueryDedupeTTL   = 15 * time.Minute
	routeQueryDedupeMax   = 256
)

func (c Config) agentRoutesListPrefix() string {
	return strings.TrimSpace(c.AgentRoutesListPrefix)
}

func (c Config) validateAgentRoutesListPrefix() error {
	prefix := c.agentRoutesListPrefix()
	if prefix == "" {
		return nil
	}
	if err := validateSingleAgentPrefix(prefix, "agent_routes_list_prefix", c.agentReplySuffix(), false); err != nil {
		return err
	}
	for _, p := range c.agentDefaultPrefixes() {
		if prefixesOverlap(p, prefix) {
			return fmt.Errorf("agent_routes_list_prefix %q conflicts with default prefix %q", prefix, p)
		}
	}
	for _, r := range c.agentPrefixRoutes() {
		if prefixesOverlap(r.Prefix, prefix) {
			return fmt.Errorf("agent_routes_list_prefix %q conflicts with agent_prefix_routes entry %q", prefix, r.Prefix)
		}
	}
	for _, a := range c.agentModelAliases() {
		if prefixesOverlap(a.Prefix, prefix) {
			return fmt.Errorf("agent_routes_list_prefix %q conflicts with agent_model_aliases entry %q", prefix, a.Prefix)
		}
	}
	return nil
}

func whatsappAgentRoutesList(m Message, cfg Config) bool {
	if !cfg.agentPrefixOn() {
		return false
	}
	prefix := cfg.agentRoutesListPrefix()
	if prefix == "" || !m.Mine || m.Edited || m.ViewOnce || m.Type == "SYSTEM" {
		return false
	}
	raw := agentCandidateText(m)
	if agentReplyText(m.Text, cfg.agentReplySuffix()) || agentReplyText(raw, cfg.agentReplySuffix()) {
		return false
	}
	text := strings.TrimSpace(stripLeadingMentions(strings.TrimSpace(raw)))
	text = strings.TrimRight(text, " 。.!！?？")
	return strings.EqualFold(text, prefix)
}

func (a *agentRunner) prepareRoutesListEvent(chatJID string, m Message) (accepted bool, launch func()) {
	if !whatsappAgentRoutesList(m, a.cfg()) {
		return false, nil
	}
	now := a.now()
	if m.At.Before(a.since) || now.Sub(m.At) > agentMaxMessageAge {
		return false, nil
	}
	curAcc := a.currentAccountJID()
	a.mu.Lock()
	seen := a.recordRouteQueryLocked(a.msgKey(chatJID, m.ID), now)
	gen := a.accountGen
	accountJID := a.accountJID
	if accountJID == "" {
		accountJID = curAcc
	}
	a.mu.Unlock()
	if seen {
		return true, nil
	}
	text := formatAgentRoutesList(a.cfg())
	return true, func() {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			ctx, cancel := context.WithTimeout(a.bgCtx(), 15*time.Second)
			defer cancel()
			a.answerStopForAccount(ctx, gen, accountJID, m, text)
		}()
	}
}

func formatAgentRouteSummaryLine(r agentPrefixRoute, defaultLauncher string) string {
	prefix := strings.TrimSpace(r.Prefix)
	if r.Target == agentRouteTargetMain {
		defaultLauncher = ""
	}
	cands := buildRouteCandidates(&r, defaultLauncher, "", "", "")
	primary := ""
	if r.Target == agentRouteTargetMain {
		primary = "主对话"
	} else if len(cands) > 0 {
		primary = cands[0].label()
	}
	if primary == "" {
		primary = "默认配置"
	}
	var notes []string
	if r.Promote {
		notes = append(notes, "主动提升")
	}
	if r.Retry.MaxAttempts > 0 {
		notes = append(notes, fmt.Sprintf("重试 %d 次", r.Retry.MaxAttempts))
	}
	if len(cands) > 1 {
		fbs := make([]string, 0, len(cands)-1)
		for _, c := range cands[1:] {
			if lbl := c.label(); lbl != "" {
				fbs = append(fbs, lbl)
			}
		}
		if len(fbs) > 0 {
			notes = append(notes, "降级："+strings.Join(fbs, " → "))
		}
	}
	line := "- " + prefix + " → " + primary
	if len(notes) > 0 {
		line += "（" + strings.Join(notes, "；") + "）"
	}
	return line
}

// formatAgentRoutesList renders a neutral Chinese summary of active routes and model aliases.
func formatAgentRoutesList(cfg Config) string {
	var b strings.Builder
	b.WriteString(agentRoutesListHeader)

	routes := cfg.agentPrefixRoutes()
	routePrefixes := make(map[string]bool, len(routes))
	for _, r := range routes {
		routePrefixes[strings.ToLower(strings.TrimSpace(r.Prefix))] = true
	}

	if cfg.agentPrefixOn() {
		var defaults []string
		for _, p := range cfg.agentDefaultPrefixes() {
			if !routePrefixes[strings.ToLower(strings.TrimSpace(p))] {
				defaults = append(defaults, p)
			}
		}
		if len(defaults) > 0 {
			defLabel := cleanRouteLabelToken(cfg.AgentLauncher)
			if defLabel == "" {
				defLabel = "默认配置"
			}
			b.WriteString("\n\n默认入口：\n- ")
			b.WriteString(strings.Join(defaults, "、"))
			b.WriteString(" → ")
			b.WriteString(defLabel)
		}
	}

	if len(routes) > 0 {
		b.WriteString("\n\n路由入口：")
		for _, r := range routes {
			b.WriteString("\n")
			b.WriteString(formatAgentRouteSummaryLine(r, cfg.AgentLauncher))
		}
	}

	aliases := cfg.agentModelAliases()
	if len(aliases) > 0 {
		b.WriteString("\n\n模型别名：")
		for _, r := range aliases {
			b.WriteString("\n")
			b.WriteString(formatAgentRouteSummaryLine(r, cfg.AgentLauncher))
		}
	}

	if prefix := cfg.agentRoutesListPrefix(); prefix != "" {
		b.WriteString("\n\n发 ")
		b.WriteString(prefix)
		b.WriteString(" 查看本列表；发 /stop（/停止、/停）中止当前回复。")
	} else {
		b.WriteString("\n\n发 /stop（/停止、/停）中止当前回复。")
	}
	return b.String()
}

func (a *agentRunner) recordRouteQueryLocked(id string, now time.Time) bool {
	if a.routeQueries == nil {
		a.routeQueries = map[string]time.Time{}
	}
	for k, ts := range a.routeQueries {
		if now.Sub(ts) > routeQueryDedupeTTL {
			delete(a.routeQueries, k)
		}
	}
	if _, seen := a.routeQueries[id]; seen {
		return true
	}
	for len(a.routeQueries) >= routeQueryDedupeMax {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, ts := range a.routeQueries {
			if first || ts.Before(oldestTime) {
				oldestKey, oldestTime, first = k, ts, false
			}
		}
		delete(a.routeQueries, oldestKey)
	}
	a.routeQueries[id] = now
	return false
}
