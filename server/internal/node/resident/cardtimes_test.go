package resident

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// When the hub answers a waiting card but the reply cannot be written to the runtime (its connection broke before it
// received the outcome), CardTimes keeps the creation time so the runtime's next ask reaches the hub as the same card
// and gets the recorded answer. Once a reply is written, the time is forgotten.
func TestCardTimesKeepsTimeWhenAnswerReplyFails(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)
	var auth hooks.Authorizer

	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	var mu sync.Mutex
	var seen []time.Time
	asked := make(chan struct{}, 2)
	answer := make(chan proto.Resolution, 2)
	hub.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
		var p struct {
			Interaction proto.Interaction `json:"interaction"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		seen = append(seen, p.Interaction.CreatedAt)
		mu.Unlock()
		asked <- struct{}{}
		select {
		case res := <-answer:
			return res, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var served sync.WaitGroup
	served.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	served.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	t.Cleanup(func() {
		_ = hubEnd.Close()
		_ = linkEnd.Close()
		served.Wait()
	})

	startRuntime := func(times *CardTimes, at time.Time) (runtimeEnd net.Conn, returned, replied chan struct{}, stop func()) {
		runtimeEnd, nodeEnd := net.Pipe()
		node := rpc.New("n", nodeEnd)
		node.TrackReplies = true
		returned, replied = make(chan struct{}, 1), make(chan struct{}, 1)
		node.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
			var ix proto.Interaction
			if err := json.Unmarshal(params, &ix); err != nil {
				return nil, err
			}
			ix.Resumable, ix.ExpiresAt = true, time.Now().Add(time.Hour)
			ctx, done := times.Ask(ctx, "example", &ix, at, node.Done())
			res, _, err := auth.Authorize(ctx, link, ix, "")
			done()
			rpc.AfterReply(ctx, func() { replied <- struct{}{} })
			returned <- struct{}{}
			return res, err
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = node.Serve(context.Background(), nodeEnd) })
		return runtimeEnd, returned, replied, func() { _ = runtimeEnd.Close(); _ = nodeEnd.Close(); wg.Wait() }
	}

	reqLine := []byte(`{"id":"r1","method":"interaction.create","params":{"id":"ix-1","session_id":"s1","kind":"permission","tool_name":"shell","tool_input":{"command":"make"}}}` + "\n")
	t1 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)
	rt1, returned1, replied1, stop1 := startRuntime(times, t1)

	// Write the request without reading any reply so the node's reply write blocks on net.Pipe.
	if _, err := rt1.Write(reqLine); err != nil {
		stop1()
		t.Fatalf("write request: %v", err)
	}
	<-asked
	answer <- proto.Resolution{Allow: proto.Bool(true)}
	<-returned1
	// Close the runtime end while the node is writing the reply; the write fails before the runtime reads the outcome.
	_ = rt1.Close()
	<-replied1
	stop1()

	// The time must still be remembered in memory and on disk (for a restarted node too).
	reloaded := NewCardTimes(dir)
	var probe proto.Interaction
	probe.ID, probe.SessionID, probe.Kind, probe.ToolName, probe.ToolInput, probe.Resumable =
		"ix-1", "s1", proto.IxPermission, "shell", json.RawMessage(`{"command":"make"}`), true
	_, _ = reloaded.Ask(context.Background(), "example", &probe, t1.Add(time.Minute), nil)
	if !probe.CreatedAt.Equal(t1) {
		t.Fatalf("reloaded time after failed reply write = %s, want %s", probe.CreatedAt, t1)
	}

	// On reconnect, the runtime asks again and reads the reply; the hub sees the original time, and then the node forgets it.
	rt2, _, replied2, stop2 := startRuntime(reloaded, t1.Add(2*time.Minute))
	defer stop2()
	rtPeer := rpc.New("rt", rt2)
	var rtWG sync.WaitGroup
	rtWG.Go(func() { _ = rtPeer.Serve(context.Background(), rt2) })
	defer func() { _ = rt2.Close(); rtWG.Wait() }()

	answer <- proto.Resolution{Allow: proto.Bool(true)}
	var got proto.Resolution
	if err := rtPeer.Call(context.Background(), "interaction.create", map[string]any{
		"id": "ix-1", "session_id": "s1", "kind": proto.IxPermission, "tool_name": "shell", "tool_input": map[string]any{"command": "make"},
	}, &got); err != nil || got.Allow == nil || !*got.Allow {
		t.Fatalf("second ask got %+v, %v", got, err)
	}
	<-replied2

	mu.Lock()
	timesSeen := append([]time.Time(nil), seen...)
	mu.Unlock()
	if len(timesSeen) != 2 || !timesSeen[0].Equal(t1) || !timesSeen[1].Equal(t1) {
		t.Fatalf("hub saw creation times %v, want [%s %s]", timesSeen, t1, t1)
	}
	var kept map[string]time.Time
	raw, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil || len(kept) != 0 {
		t.Fatalf("kept after delivered answer = %q (%v), want empty map", raw, err)
	}
}

func TestCardTimesDamagedFileStartsClean(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run", "runtime-cards.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}

	t1 := time.Unix(1_700_000_000, 0).UTC()
	times := newCardTimes(dir, func() time.Time { return t1 })
	ix := proto.Interaction{ID: "ix-1", SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true, ExpiresAt: time.Now().Add(time.Hour)}
	ctx, done := times.Ask(context.Background(), "example", &ix, t1, nil)
	if !ix.CreatedAt.Equal(t1) {
		t.Fatalf("CreatedAt = %s, want %s", ix.CreatedAt, t1)
	}
	// Trigger Up (remember) without ending the card: drop the hub link while the ask waits.
	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		_ = hubEnd.Close()
		return nil, context.Canceled
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	wg.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	_, _, _ = (&hooks.Authorizer{}).Authorize(ctx, link, ix, "")
	done()
	_ = hubEnd.Close()
	_ = linkEnd.Close()
	wg.Wait()

	reloaded := newCardTimes(dir, func() time.Time { return t1.Add(time.Minute) })
	again := ix
	_, _ = reloaded.Ask(context.Background(), "example", &again, t1.Add(time.Minute), nil)
	if !again.CreatedAt.Equal(t1) {
		t.Fatalf("reloaded CreatedAt = %s, want %s", again.CreatedAt, t1)
	}
}

func TestCardTimesBoundAndExpiry(t *testing.T) {
	dir := t.TempDir()
	clock := time.Unix(1_700_000_000, 0).UTC()
	times := newCardTimes(dir, func() time.Time { return clock })

	const extra = 25
	total := occurrenceMax + extra
	for i := range total {
		at := clock.Add(time.Duration(i) * time.Second)
		ix := proto.Interaction{ID: fmt.Sprintf("ix-%d", i), SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true}
		times.first.remember(cardKey("example", ix), at)
	}

	var kept map[string]time.Time
	raw, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil {
		t.Fatalf("read persisted times: %v", err)
	}
	if len(kept) != occurrenceMax {
		t.Fatalf("persisted entries = %d, want %d", len(kept), occurrenceMax)
	}
	for i := range extra {
		ix := proto.Interaction{ID: fmt.Sprintf("ix-%d", i), SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true}
		if _, ok := times.first.recall(cardKey("example", ix)); ok {
			t.Fatalf("evicted oldest entry %d was still recalled", i)
		}
	}
	newest := proto.Interaction{ID: fmt.Sprintf("ix-%d", total-1), SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true}
	newestAt := clock.Add(time.Duration(total-1) * time.Second)
	if got, ok := times.first.recall(cardKey("example", newest)); !ok || !got.Equal(newestAt) {
		t.Fatalf("newest entry recall = (%s, %v), want (%s, true)", got, ok, newestAt)
	}

	// Just before cardTimeKeep, still recalled; at cardTimeKeep, expired and compacted out.
	clock = newestAt.Add(cardTimeKeep - time.Second)
	if _, ok := times.first.recall(cardKey("example", newest)); !ok {
		t.Fatal("entry expired before retention window")
	}
	clock = newestAt.Add(cardTimeKeep)
	if _, ok := times.first.recall(cardKey("example", newest)); ok {
		t.Fatal("entry recalled at retention boundary")
	}
	reloaded := newCardTimes(dir, func() time.Time { return clock })
	if _, ok := reloaded.first.recall(cardKey("example", newest)); ok {
		t.Fatal("expired entry survived reload")
	}
}

func TestCardTimesIgnoresNonResumableCard(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)
	t1 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)
	t2 := t1.Add(time.Minute)

	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return proto.Resolution{Allow: proto.Bool(true)}, nil
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	wg.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	defer func() { _ = hubEnd.Close(); _ = linkEnd.Close(); wg.Wait() }()

	ix := proto.Interaction{ID: "ix-ephemeral", SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: false, ExpiresAt: time.Now().Add(time.Hour)}
	ctx, done := times.Ask(context.Background(), "example", &ix, t1, nil)
	if !ix.CreatedAt.Equal(t1) {
		t.Fatalf("first CreatedAt = %s, want %s", ix.CreatedAt, t1)
	}
	if _, ok, err := (&hooks.Authorizer{}).Authorize(ctx, link, ix, ""); err != nil || !ok {
		t.Fatalf("Authorize = (%v, %v), want (true, nil)", ok, err)
	}
	done()
	if _, err := os.Stat(filepath.Join(dir, "run", "runtime-cards.json")); !os.IsNotExist(err) {
		t.Fatalf("non-resumable card wrote hint file: %v", err)
	}

	ix2 := ix
	_, done2 := times.Ask(context.Background(), "example", &ix2, t2, nil)
	done2()
	if !ix2.CreatedAt.Equal(t2) {
		t.Fatalf("second CreatedAt = %s, want %s", ix2.CreatedAt, t2)
	}
}

func TestCardKeyDistinguishesContentAndNullToolInput(t *testing.T) {
	base := proto.Interaction{ID: "ix-1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "shell", ToolInput: json.RawMessage(`null`), Summary: "make"}
	otherSummary := base
	otherSummary.Summary = "make deploy"
	if cardKey("example", base) == cardKey("example", otherSummary) {
		t.Fatal("null tool_input ignored summary")
	}
	withInput := base
	withInput.ToolInput = json.RawMessage(`{"command":"make"}`)
	otherInput := base
	otherInput.ToolInput = json.RawMessage(`{"command":"make deploy"}`)
	if cardKey("example", withInput) == cardKey("example", otherInput) {
		t.Fatal("different tool_input collided")
	}
}

func TestCardKeyDistinguishesFieldSchema(t *testing.T) {
	base := proto.Interaction{ID: "ix-1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "shell", ToolInput: json.RawMessage(`{"command":"make"}`)}
	emptySlice := base
	emptySlice.Fields = []proto.Field{}
	if cardKey("example", base) != cardKey("example", emptySlice) {
		t.Fatal("nil and empty Fields produced different keys")
	}

	token := proto.Field{Key: "token", Label: "API token", Placeholder: "sk-...", Secret: true, Optional: false}
	withField := base
	withField.Fields = []proto.Field{token}
	if cardKey("example", base) == cardKey("example", withField) {
		t.Fatal("card with field collided with card without fields")
	}

	for _, tc := range []struct {
		name   string
		fields []proto.Field
	}{
		{"key", []proto.Field{{Key: "passphrase", Label: token.Label, Placeholder: token.Placeholder, Secret: token.Secret, Optional: token.Optional}}},
		{"label", []proto.Field{{Key: token.Key, Label: "Deploy token", Placeholder: token.Placeholder, Secret: token.Secret, Optional: token.Optional}}},
		{"placeholder", []proto.Field{{Key: token.Key, Label: token.Label, Placeholder: "other", Secret: token.Secret, Optional: token.Optional}}},
		{"secret", []proto.Field{{Key: token.Key, Label: token.Label, Placeholder: token.Placeholder, Secret: false, Optional: token.Optional}}},
		{"optional", []proto.Field{{Key: token.Key, Label: token.Label, Placeholder: token.Placeholder, Secret: token.Secret, Optional: true}}},
		{"extra field", []proto.Field{token, {Key: "note", Label: "Note", Optional: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := base
			other.Fields = tc.fields
			if cardKey("example", withField) == cardKey("example", other) {
				t.Fatalf("fields differing only in %s collided", tc.name)
			}
		})
	}
}

func TestCardTimesLocalExitForgetsAndKeepsOnReplyWriteFailure(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)
	t1 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)

	// First attempt is cut off at the hub, leaving t1 persisted on disk.
	ix := proto.Interaction{ID: "ix-local", SessionID: "s1", Kind: proto.IxPermission, ToolName: "shell", ToolInput: json.RawMessage(`{"command":"make"}`), Resumable: true, ExpiresAt: time.Now().Add(time.Hour)}
	ctx, done := times.Ask(context.Background(), "example", &ix, t1, nil)
	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		_ = hubEnd.Close()
		return nil, context.Canceled
	}
	var hubWG sync.WaitGroup
	hubWG.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	hubWG.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	_, _, _ = (&hooks.Authorizer{}).Authorize(ctx, link, ix, "")
	done()
	_ = hubEnd.Close()
	_ = linkEnd.Close()
	hubWG.Wait()

	startLocalRuntime := func(times *CardTimes, at time.Time) (runtimeEnd net.Conn, returned, replied chan struct{}, stop func()) {
		runtimeEnd, nodeEnd := net.Pipe()
		node := rpc.New("n", nodeEnd)
		node.TrackReplies = true
		returned, replied = make(chan struct{}, 1), make(chan struct{}, 1)
		node.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
			var req proto.Interaction
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			req.Resumable, req.ExpiresAt = true, time.Now().Add(time.Hour)
			_, finish := times.Ask(ctx, "example", &req, at, node.Done())
			// Settle locally without calling hooks.Authorize.
			finish()
			finish() // idempotent
			rpc.AfterReply(ctx, func() { replied <- struct{}{} })
			returned <- struct{}{}
			return proto.Resolution{Allow: proto.Bool(true)}, nil
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = node.Serve(context.Background(), nodeEnd) })
		return runtimeEnd, returned, replied, func() { _ = runtimeEnd.Close(); _ = nodeEnd.Close(); wg.Wait() }
	}

	reqLine := []byte(`{"id":"r1","method":"interaction.create","params":{"id":"ix-local","session_id":"s1","kind":"permission","tool_name":"shell","tool_input":{"command":"make"}}}` + "\n")

	// When the local outcome's reply write fails, t1 stays remembered.
	rt1, returned1, replied1, stop1 := startLocalRuntime(times, t1.Add(time.Minute))
	if _, err := rt1.Write(reqLine); err != nil {
		stop1()
		t.Fatalf("write request: %v", err)
	}
	<-returned1
	_ = rt1.Close()
	<-replied1
	stop1()

	reloaded := NewCardTimes(dir)
	probe := ix
	_, _ = reloaded.Ask(context.Background(), "example", &probe, t1.Add(2*time.Minute), nil)
	if !probe.CreatedAt.Equal(t1) {
		t.Fatalf("reloaded time after failed local reply write = %s, want %s", probe.CreatedAt, t1)
	}

	// Once the local outcome reaches the runtime, t1 is forgotten from memory and disk.
	rt2, _, replied2, stop2 := startLocalRuntime(reloaded, t1.Add(3*time.Minute))
	defer stop2()
	rtPeer := rpc.New("rt", rt2)
	var rtWG sync.WaitGroup
	rtWG.Go(func() { _ = rtPeer.Serve(context.Background(), rt2) })
	defer func() { _ = rt2.Close(); rtWG.Wait() }()

	var got proto.Resolution
	if err := rtPeer.Call(context.Background(), "interaction.create", map[string]any{
		"id": "ix-local", "session_id": "s1", "kind": proto.IxPermission, "tool_name": "shell", "tool_input": map[string]any{"command": "make"},
	}, &got); err != nil || got.Allow == nil || !*got.Allow {
		t.Fatalf("local ask got %+v, %v", got, err)
	}
	<-replied2

	var kept map[string]time.Time
	raw, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil || len(kept) != 0 {
		t.Fatalf("kept after delivered local outcome = %q (%v), want empty map", raw, err)
	}
	tNext := t1.Add(4 * time.Minute)
	fresh := ix
	_, doneFresh := reloaded.Ask(context.Background(), "example", &fresh, tNext, nil)
	doneFresh()
	if !fresh.CreatedAt.Equal(tNext) {
		t.Fatalf("next ask CreatedAt = %s, want %s", fresh.CreatedAt, tNext)
	}
}
