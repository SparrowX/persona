package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
)

// Terminal rewind detection lives in node/agentexec/termhost (rewind.go); this file adapts the Node's dialog cache,
// pane reader and transcript push lock to termhost.RewindDeps (#5396).

func (n *Node) seeTerminalRewind(id, pane, plain string, p *paneDialog) {
	termhost.DetectTerminalRewind(rewindDeps{n: n, p: p}, id, pane, plain)
}

type rewindDeps struct {
	n *Node
	p *paneDialog
}

var _ termhost.RewindDeps = rewindDeps{}

func (d rewindDeps) PlainScreen(pane string) bool    { return d.n.plainScreen(pane) }
func (d rewindDeps) TranscriptPath(id string) string { return d.n.transcriptPath(id) }

func (d rewindDeps) MarkLooked(key string) bool {
	d.n.dialogs.mu.Lock()
	seen := d.p.rewindLooked == key
	d.p.rewindLooked = key
	d.n.dialogs.mu.Unlock()
	return seen
}

func (d rewindDeps) ReadPaneANSI(ctx context.Context, pane string, lines int) (string, error) {
	return d.n.readPaneANSI(ctx, pane, "visible", lines)
}

func (d rewindDeps) ReadPaneRecent(ctx context.Context, pane string, lines int) (string, error) {
	return d.n.readPane(ctx, pane, "recent", lines)
}

func (d rewindDeps) LastPrompt(id string) (termhost.RewindPrompt, bool) {
	f, err := d.n.file(id)
	if err != nil {
		return termhost.RewindPrompt{}, false
	}
	d.n.refresh(id, f)
	last, ok := f.LastPrompt()
	if !ok {
		return termhost.RewindPrompt{}, false
	}
	return termhost.NewRewindPrompt(last.UUID, last.Text, last.Before, last.First), true
}

func (d rewindDeps) ApplyRewind(id, promptUUID string) {
	f, err := d.n.file(id)
	if err != nil {
		return
	}
	mu := d.n.pushLock(id)
	mu.Lock()
	span, ok := f.RewoundAt(promptUUID)
	if ok {
		d.n.applyRewound(id, f, span)
	}
	mu.Unlock()
	if ok {
		d.n.logf("session %s: rewound in its terminal to before its last prompt (seen on the screen)", id)
		if d.n.events != nil {
			d.n.events.Poke(true)
		}
	}
}
