package node

import (
	"context"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// Root process-bound adapters for assistant mid-turn interjection (#3278, #4883); the pure version,
// predicate and prompt-note helpers live in internal/node/assistant/interject.go.

// midTurn says whether a message to p now comes in the middle of a turn: it is Claude on the CLI, busy answering. Such
// a message always carries nodeassistant.InterjectNote, whatever the background setting: without it the model went on
// with its tool calls for minutes and never said a word to the user who asked what was going on (#4883). Called before
// the message marks it busy. A model recovery's resend is not such a message, though it finds p busy: that busy is the
// recovery's hold on the failed turn the resend continues, and assistantSend asks neither midTurn nor interjects for it (#10178).
func (p *assistantProc) midTurn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return nodeassistant.MidTurn(p.agent, p.busy, p.finalMessage)
}

// interjects says whether a message to p now goes in as an interjection that moves foreground work to the background:
// it comes mid-turn, and its init said a Claude Code that takes background_tasks. Called before the message marks it
// busy; never for a model recovery's resend, which the user did not send (midTurn).
func (p *assistantProc) interjects() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return nodeassistant.Interjects(p.agent, p.claudeVersion, p.busy, p.finalMessage)
}

// backgroundForeground moves what p runs in the foreground (Bash commands, subagents) to the background. Best effort:
// the message is in already, and a refusal only means it waits for the next tool boundary as before.
func (n *Node) backgroundForeground(p *assistantProc) {
	go func() {
		if err := p.control(context.Background(), map[string]any{"subtype": "background_tasks"}); err != nil {
			n.logf("assistant %s: move foreground work to the background for a message: %v", short(p.id), err)
			return
		}
		n.logger.Printf("assistant %s: a message came while it answered: foreground work moved to the background", short(p.id))
	}()
}
