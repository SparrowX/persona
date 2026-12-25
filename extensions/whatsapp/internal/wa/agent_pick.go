package wa

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// Inline launcher and computer naming (matching the existing Feishu extension's /agent):
// A request can name the launcher and/or computer as its first words (e.g. "/agent <computer> <launcher> fix it"),
// at most one of each, in either order, restricted to names listed in agent_launchers / agent_machines.

type agentPick struct {
	Launcher string
	Machine  string
}

const pickSeparators = ":：,，"

func (c Config) agentPick(task string) (agentPick, string) {
	var pick agentPick
	rest := strings.TrimSpace(task)
	for {
		word, after := pickWord(rest)
		if l := listedName(c.AgentLaunchers, word); l != "" && pick.Launcher == "" {
			pick.Launcher = l
		} else if m := listedName(c.AgentMachines, word); m != "" && pick.Machine == "" {
			pick.Machine = m
		} else {
			return pick, rest
		}
		rest = after
	}
}

func pickWord(s string) (word, rest string) {
	between := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(pickSeparators, r) }
	end := strings.IndexFunc(s, between)
	if end < 0 {
		return s, ""
	}
	return s[:end], strings.TrimLeftFunc(s[end:], between)
}

func listedName(names []string, name string) string {
	if name == "" {
		return ""
	}
	for _, n := range names {
		if n = strings.TrimSpace(n); strings.EqualFold(n, name) {
			return n
		}
	}
	return ""
}

func (c Config) validateAgentPicks() error {
	if len(c.AgentLaunchers) > maxAgentLaunchers {
		return fmt.Errorf("agent_launchers allows at most %d items", maxAgentLaunchers)
	}
	for _, l := range c.AgentLaunchers {
		if l = strings.TrimSpace(l); listedName(c.AgentMachines, l) != "" {
			return fmt.Errorf("agent_launchers and agent_machines both list %q: a request could not say which one it names", l)
		}
	}
	return nil
}

func agentOtherLauncherText(named, ran string) string {
	return "没有用上启动器「" + named + "」（这台电脑上找不到它），这次用的是「" + ran + "」。"
}

func (a *agentRunner) tellLauncher(ctx context.Context, run *AgentRun, named, ran string) {
	if named == "" || ran == "" || strings.EqualFold(named, ran) {
		return
	}
	a.postAgentNote(ctx, run, agentOtherLauncherText(named, ran), "say "+run.MessageID+" runs on "+ran+", not "+named)
}

func (a *agentRunner) postAgentNote(ctx context.Context, run *AgentRun, text, logDesc string) {
	a.sendMu.Lock()
	a.mu.Lock()
	gone := !a.runActiveLocked(run) || run.State == "stopped" || run.State == "failed" || run.State == "replied"
	a.mu.Unlock()
	if gone {
		a.sendMu.Unlock()
		return
	}
	ids, err := a.replyInChat(ctx, run, text, a.cfg().agentReplySuffix())
	a.sendMu.Unlock()
	if err != nil {
		if !errors.Is(err, errRunInvalidated) {
			a.logf("whatsapp agent: %s: %v", logDesc, err)
		}
		return
	}
	if len(ids) == 0 {
		return
	}
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return
	}
	for _, id := range ids {
		if id != "" && !slices.Contains(run.ReplyIDs, id) {
			run.ReplyIDs = append(run.ReplyIDs, id)
		}
	}
	a.mu.Unlock()
	a.save()
}
