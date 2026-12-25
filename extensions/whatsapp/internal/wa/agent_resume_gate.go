package wa

import (
	"fmt"
	"time"
)

// Experimental resume gate (agent_continue_gate): starts a fresh conversation when the previous
// conversation has been idle longer than agent_continue_idle_hours or exceeds agent_continue_max_tokens
// (or 40% of its model context window), matching the existing Feishu extension's /agent behavior.

type resumeVerdict int

const (
	resumeKeep resumeVerdict = iota
	resumeFreshIdle
	resumeFreshContext
)

// agentResumeWindowShare is the share of the model's context window (in fifths: 2/5 = 40%) past
// which a conversation is not resumed regardless of agent_continue_max_tokens.
const agentResumeWindowShare = 2

func resumeGated(prev *AgentRun) bool {
	if prev == nil {
		return false
	}
	return !prev.MainSession && prev.RouteTarget != "main" && prev.RouteTarget != "session"
}

func (a *agentRunner) resumeIdleVerdictLocked(run, prev *AgentRun, idle time.Duration, now time.Time) (resumeVerdict, time.Duration) {
	var last time.Time
	for _, r := range a.runs {
		if r == nil || r == run || r.MachineID != prev.MachineID || r.SessionID != prev.SessionID {
			continue
		}
		if r.isOpen() {
			return resumeKeep, 0
		}
		at := r.StartedAt
		if r.EndedAt != nil && r.EndedAt.After(at) {
			at = *r.EndedAt
		}
		if at.After(last) {
			last = at
		}
	}
	if last.IsZero() {
		return resumeKeep, 0
	}
	if since := now.Sub(last); since > idle {
		return resumeFreshIdle, since
	}
	return resumeKeep, 0
}

func resumeContextVerdict(s hubSession, maxTokens int) resumeVerdict {
	limit := maxTokens
	if s.ContextWindow > 0 {
		if w := s.ContextWindow / 5 * agentResumeWindowShare; w < limit {
			limit = w
		}
	}
	if s.ContextTokens > 0 && s.ContextTokens >= limit {
		return resumeFreshContext
	}
	return resumeKeep
}

func resumeRestartNote(v resumeVerdict, idleFor time.Duration, tokens int) string {
	why := ""
	switch v {
	case resumeFreshIdle:
		why = "已经 " + agentIdleText(idleFor) + "没有动静"
	case resumeFreshContext:
		why = fmt.Sprintf("的上下文已有约 %dK token", (tokens+500)/1000)
	default:
		return ""
	}
	return "按理这条请求会接着之前那段对话，但那段对话" + why + "，所以这次新开了一段，你不记得之前做过什么；聊天里之前的消息在下面的上下文里，需要更早的细节再自己查。"
}

func agentIdleText(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	}
	return fmt.Sprintf("%d 小时", int(d/time.Hour))
}
