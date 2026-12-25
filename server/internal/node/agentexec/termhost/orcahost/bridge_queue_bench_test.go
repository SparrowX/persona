package orcahost

import (
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/rpc"
)

// BenchmarkOrcaRefresh is what the bridge does every 1.5 seconds, with eight chats and nothing new: how long it takes
// against the fake Orca, and how many calls it makes. With "no queues", an Orca without them, it is the refresh from
// before the bridge read the chats' waiting messages (#41192).
func BenchmarkOrcaRefresh(b *testing.B) {
	for _, bm := range []struct {
		name, state string
		caps        []string
	}{
		{"working, no queues", "working", append([]string{orcart.CapActivityMarks}, orcaisotest.ControlsCaps...)},
		{"working", "working", orcaisotest.QueueCaps},
		{"at rest", "done", orcaisotest.QueueCaps},
	} {
		b.Run(bm.name, func(b *testing.B) {
			fake := orcarttest.New(b)
			fake.SetStatus(map[string]any{"capabilities": bm.caps})
			agents := []any{}
			for i := range 8 {
				agents = append(agents, map[string]any{"paneKey": fmt.Sprintf("structured-agent-session-chat-%d:leaf", i), "agentType": "codex",
					"state": bm.state, "updatedAt": 1793850000000 + i, "stateStartedAt": 1793850000000 + i, "conversationName": "Fix the build"})
			}
			fake.SetWorktrees(map[string]any{"worktreeId": "repo::/w/app", "path": "/w/app", "hostId": "local", "agents": agents})
			q := orcarttest.NewQueue(orcart.SteerInject, nil)
			if bm.state == "working" {
				q.Run()
			}
			fake.Handle("agentSession.history", func(map[string]any) any {
				return map[string]any{"ok": true, "page": q.Page(map[string]any{"epoch": "ep-1", "fence": 2}), "providerSession": map[string]any{"id": "thread"}}
			})
			fake.Handle("agentSession.options", func(map[string]any) any { return q.Options(map[string]any{"current": map[string]any{}}) })
			bridge := NewBridge(&orcart.Client{MetaPath: fake.MetaPath}, nil, queueLocal{}, func(string, ...any) {})
			bridge.peer = rpc.New("o", io.Discard)
			bridge.bots.at, bridge.tabsPoll, bridge.botsPoll = time.Now(), time.Hour, time.Hour
			bridge.refresh(b.Context()) // the first one reads everything
			fake.Reset()
			for b.Loop() {
				bridge.refresh(b.Context())
			}
			calls := len(fake.Trace()) + fake.Count("worktree.ps") + fake.Count("status.get")
			b.ReportMetric(float64(calls)/float64(b.N), "calls/op")
		})
	}
}
