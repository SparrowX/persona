//go:build orcaiso

package orcahost_test

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Live check of Orca chat requests against a real isolated Orca (#41220, docs/operations/testing.md "Isolated Orca
// runtime (#17058)"): run with PERSONA_ORCA_ISO_SERVER set to 1.4.322 (person-only) or 1.4.319 (takes answers).
// Verifies TakesAnswers with nothing changed in Orca, one card (to read on 1.4.321+, answerable on older), permission
// mode refusal on 1.4.321+, and that the card disappears once the request ends in Orca (via Stop on 1.4.321+, or via
// answering on older).
func TestOrcaIsolatedChatAnswers(t *testing.T) {
	const id = "3f0c9a52-1d7e-4b86-a0c4-5e2d8b7f6a29"
	o := orcaisotest.Start(t)
	ctx := orcaisotest.Context(t)

	st, err := o.Client.Probe(ctx)
	if err != nil {
		t.Fatalf("status.get: %v", err)
	}
	wantTakes := !orcaAtLeast(st.AppVersion, 1, 4, 321)
	takes, err := o.Client.TakesAnswers(ctx)
	if err != nil || takes != wantTakes {
		t.Fatalf("Orca %s TakesAnswers = (%v, %v), want (%v, nil)", st.AppVersion, takes, err, wantTakes)
	}
	// Probing TakesAnswers must leave no side-effect session in Orca.
	trees, err := o.Client.AllWorktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range trees {
		for _, a := range w.Agents {
			if strings.Contains(a.PaneKey, orcart.NoSession) {
				t.Fatalf("TakesAnswers created a session in Orca: %+v", a)
			}
		}
	}

	agent := o.ChatAgent(t, "grok", false)
	if err := o.Client.CreateChat(ctx, "persona-"+id, "", "id:"+o.Space, "grok", "start", nil, map[string]string{"permissionMode": "ask"}); err != nil {
		t.Fatal(err)
	}
	if takesAfter, err := o.Client.TakesAnswers(ctx); err != nil || takesAfter != wantTakes {
		t.Fatalf("Orca %s TakesAnswers with open chat = (%v, %v), want (%v, nil)", st.AppVersion, takesAfter, err, wantTakes)
	}

	bridgeEnd, nodeEnd := net.Pipe()
	runCtx, cancel := context.WithCancel(t.Context())
	peer := rpc.New("n", nodeEnd)
	var mu sync.Mutex
	var cards []proto.Interaction
	var ends []chan proto.Resolution
	var cancels []string
	var rows []*orcawire.SessionRow
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "interaction.create" {
			return map[string]any{"ok": true}, nil
		}
		var p struct {
			Interaction *proto.Interaction `json:"interaction"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		end := make(chan proto.Resolution, 1)
		mu.Lock()
		cards = append(cards, *p.Interaction)
		ends = append(ends, end)
		mu.Unlock()
		select {
		case res := <-end:
			return res, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	peer.OnEvent = func(event string, params json.RawMessage) {
		mu.Lock()
		defer mu.Unlock()
		switch event {
		case "runtime.sessions":
			var p struct {
				Sessions []*orcawire.SessionRow `json:"sessions"`
			}
			if json.Unmarshal(params, &p) == nil {
				rows = p.Sessions
			}
		case "interaction.cancel":
			var p struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(params, &p) == nil {
				cancels = append(cancels, p.ID)
			}
		}
	}
	nodeDone, bridgeDone := make(chan error, 1), make(chan error, 1)
	go func() { nodeDone <- peer.Serve(runCtx, nodeEnd) }()
	b := orcahost.NewBridge(o.Client, bridgeEnd, &bookBridgeLocal{book: orca.OpenBook("")}, t.Logf)
	go func() {
		bridgeDone <- b.Run(runCtx, "test", "inst", 100*time.Millisecond, 200*time.Millisecond, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		_ = bridgeEnd.Close()
		_ = nodeEnd.Close()
		<-bridgeDone
		<-nodeDone
	})

	within := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(25 * time.Second); !ok(); <-time.After(30 * time.Millisecond) {
			if time.Now().After(end) {
				mu.Lock()
				nc, ncan := len(cards), len(cancels)
				mu.Unlock()
				t.Fatalf("timed out waiting for %s (cards=%d cancels=%d outcomes=%v)", what, nc, ncan, agent.PermissionOutcomes())
			}
		}
	}

	within("stand-in prompt received", func() bool { return len(agent.Got()) >= 1 })
	agent.AskPermission(t)
	within("first permission card", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(cards) >= 1
	})
	// Wait a couple of polls to confirm no duplicate card is created.
	<-time.After(500 * time.Millisecond)
	mu.Lock()
	gotCards := slices.Clone(cards)
	var chatRow *orcawire.SessionRow
	for _, r := range rows {
		if string(r.SessionID) == id {
			cp := *r
			chatRow = &cp
		}
	}
	mu.Unlock()
	if len(gotCards) != 1 {
		t.Fatalf("got %d cards, want 1: %+v", len(gotCards), gotCards)
	}
	ix := gotCards[0]
	if ix.Kind != proto.IxPermission || ix.ToolName != "Bash" {
		t.Fatalf("unexpected card shape: %+v", ix)
	}

	if !takes {
		if !ix.TerminalOnly || ix.AnswerIn != proto.AnswerAppOrca || !ix.AnsweredElsewhere() {
			t.Fatalf("Orca %s card is not to-read: %+v", st.AppVersion, ix)
		}
		if chatRow != nil && chatRow.Capabilities != nil && slices.Contains(chatRow.Capabilities.PermissionModes, proto.ModeBypass) && chatRow.PermissionMode != proto.ModeBypass {
			t.Fatalf("Orca %s offered bypassPermissions when current mode is %q: %v", st.AppVersion, chatRow.PermissionMode, chatRow.Capabilities.PermissionModes)
		}
		// Permission mode change is refused with orca_mode_in_orca.
		var ignored any
		err := peer.Call(ctx, "session.modes", map[string]any{"session_id": id, "permission_mode": proto.ModeBypass}, &ignored)
		var re *rpc.Error
		if err == nil || !strings.Contains(err.Error(), "") {
			t.Fatalf("expected mode refusal on Orca %s, got nil", st.AppVersion)
		}
		if re, _ = err.(*rpc.Error); re == nil || !strings.Contains(string(re.Data), "orca_mode_in_orca") {
			t.Fatalf("expected orca_mode_in_orca refusal, got %v", err)
		}
		// Stop (session.interrupt) still works on 1.4.321+, cancels the request in Orca, and withdraws the card.
		var stopReply map[string]any
		if err := peer.Call(ctx, "session.interrupt", map[string]any{"session_id": id}, &stopReply); err != nil {
			t.Fatalf("session.interrupt on Orca %s: %v", st.AppVersion, err)
		}
		within("card withdrawn after interrupt in Orca", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return slices.Contains(cancels, ix.ID)
		})
		within("stand-in received cancelled permission", func() bool {
			return slices.ContainsFunc(agent.PermissionOutcomes(), func(s string) bool { return strings.Contains(s, "cancelled") })
		})
	} else {
		if ix.TerminalOnly || ix.AnswerIn != "" {
			t.Fatalf("Orca %s card unexpectedly terminal_only: %+v", st.AppVersion, ix)
		}
		mu.Lock()
		ends[0] <- proto.Resolution{Allow: proto.Bool(true)}
		mu.Unlock()
		within("stand-in received selected allow", func() bool {
			return slices.ContainsFunc(agent.PermissionOutcomes(), func(s string) bool { return strings.Contains(s, `"allow"`) })
		})
		agent.End(t)
		within("chat leaves blocked after answer", func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, r := range rows {
				if string(r.SessionID) == id {
					return r.Status != proto.StatusBlocked
				}
			}
			return false
		})
		mu.Lock()
		nCards := len(cards)
		mu.Unlock()
		if nCards != 1 {
			t.Fatalf("got %d cards after answering on Orca %s, want 1", nCards, st.AppVersion)
		}
	}
}

func orcaAtLeast(ver string, major, minor, patch int) bool {
	ver, _, _ = strings.Cut(ver, "-")
	parts := strings.Split(ver, ".")
	if len(parts) < 3 {
		return false
	}
	a, _ := strconv.Atoi(parts[0])
	b, _ := strconv.Atoi(parts[1])
	c, _ := strconv.Atoi(parts[2])
	if a != major {
		return a > major
	}
	if b != minor {
		return b > minor
	}
	return c >= patch
}
