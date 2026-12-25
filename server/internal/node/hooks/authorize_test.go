package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestHubAskUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "rpc closed", err: rpc.ErrClosed, want: true},
		{name: "dropped after send", err: rpc.ErrDropped, want: true},
		{name: "eof", err: io.EOF, want: true},
		{name: "unexpected eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "closed pipe", err: io.ErrClosedPipe, want: true},
		{name: "closed network connection", err: net.ErrClosed, want: true},
		{name: "manager cannot reach hub", err: &rpc.Error{Code: nodeproto.ErrHubAway, Message: "hub away"}, want: true},
		{name: "hub stopping", err: &rpc.Error{Code: "hub_stopping", Message: "hub stopping"}, want: true},
		{name: "hub state loading", err: &rpc.Error{Code: "state_loading", Message: "loading"}, want: true},
		{name: "temporarily unavailable", err: &rpc.Error{Code: "unavailable", Message: "unavailable"}, want: true},
		{name: "wrapped transport error", err: errors.Join(errors.New("interaction.create"), io.EOF), want: true},
		{name: "bad request", err: &rpc.Error{Code: "bad_request", Message: "bad interaction"}, want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		{name: "caller canceled", err: context.Canceled, want: false},
		{name: "ordinary failure", err: errors.New("decode failed"), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Unavailable(tc.err); got != tc.want {
				t.Fatalf("Unavailable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestAskOnceWithoutHubKeepsResumableCardAlive(t *testing.T) {
	var auth Authorizer
	for _, tc := range []struct {
		name      string
		resumable bool
		wantGone  bool
	}{
		{name: "resumable", resumable: true, wantGone: true},
		{name: "no stable id", resumable: false, wantGone: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok, err := auth.Authorize(context.Background(), nil, proto.Interaction{Resumable: tc.resumable}, "")
			if ok {
				t.Fatal("a missing hub must not answer the interaction")
			}
			if got := errors.Is(err, ErrDisconnected); got != tc.wantGone {
				t.Fatalf("ErrDisconnected = %v (%v), want %v", got, err, tc.wantGone)
			}
		})
	}
}

// An ask that ends because the node stops is not given up: its card is not withdrawn, and whoever asked asks the next
// node. One its own caller ends is withdrawn. A card that cannot be asked for again is, in both cases.
func TestAskOfAStoppingNodeKeepsItsCard(t *testing.T) {
	for _, tc := range []struct {
		name               string
		resumable, stopped bool
		kept               bool
	}{
		{"the node stops", true, true, true},
		{"the caller goes", true, false, false},
		{"the node stops, no stable id", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hubEnd, nodeEnd := net.Pipe()
			hub, node := rpc.New("h", hubEnd), rpc.New("n", nodeEnd)
			asked, withdrawn := make(chan struct{}), make(chan struct{}, 1)
			hub.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				close(asked)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			hub.OnEvent = func(string, json.RawMessage) { withdrawn <- struct{}{} }
			go func() { _ = hub.Serve(t.Context(), hubEnd) }()
			go func() { _ = node.Serve(t.Context(), nodeEnd) }()
			life, stop := context.WithCancel(t.Context())
			ctx, end := context.WithCancel(WithNodeLife(life, life))
			defer end()
			go func() {
				<-asked
				if tc.stopped {
					stop()
				} else {
					end()
				}
			}()
			_, ok, err := (&Authorizer{}).Authorize(ctx, node, proto.Interaction{ID: "ix", Resumable: tc.resumable, ExpiresAt: time.Now().Add(time.Hour)}, "")
			if ok || errors.Is(err, ErrDisconnected) != tc.kept {
				t.Fatalf("the ask ended with %v, %v", ok, err)
			}
			select {
			case <-withdrawn: // written before Authorize returned
				if tc.kept {
					t.Fatal("the card was withdrawn")
				}
			case <-time.After(map[bool]time.Duration{true: 50 * time.Millisecond, false: 10 * time.Second}[tc.kept]):
				if !tc.kept {
					t.Fatal("the card was not withdrawn")
				}
			}
			stop()
		})
	}
}

func TestWithdrawalClearsActiveCardBeforeRPCReturns(t *testing.T) {
	var asks ActiveAsks
	ix := proto.Interaction{SessionID: "session", ToolUseID: "call", Kind: proto.IxQuestion}
	plugin, cancel := context.WithCancel(t.Context())
	first, done := asks.Enter(plugin, ix)
	if !first || !asks.Active(ix.SessionID) || !asks.CoversAsk(ix.SessionID, ix.ToolUseID) {
		t.Fatal("question not active")
	}
	cancel()
	if asks.Active(ix.SessionID) || asks.CoversAsk(ix.SessionID, ix.ToolUseID) {
		t.Fatal("withdrawn card still actionable")
	}
	first, finish := asks.Enter(t.Context(), ix)
	if !first || done() || !asks.Active(ix.SessionID) || !finish() || finish() {
		t.Fatal("late completion changed replacement card")
	}
}

func TestAuthorizeWaitingCallbackReportsOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		noHub    bool
		reply    proto.Resolution
		wantUp   bool
		wantAns  bool
		wantDisc bool
	}{
		{"answered", false, proto.Resolution{Allow: proto.Bool(true)}, true, true, false},
		{"dismissed", false, proto.Resolution{Dismiss: true}, true, false, false},
		{"disconnected without hub", true, proto.Resolution{}, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var peer *rpc.Peer
			if !tc.noHub {
				hubEnd, nodeEnd := net.Pipe()
				hub, node := rpc.New("h", hubEnd), rpc.New("n", nodeEnd)
				hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
					return tc.reply, nil
				}
				go func() { _ = hub.Serve(t.Context(), hubEnd) }()
				go func() { _ = node.Serve(t.Context(), nodeEnd) }()
				t.Cleanup(func() { _ = hubEnd.Close(); _ = nodeEnd.Close() })
				peer = node
			}
			var gotUp, gotOver, gotAns bool
			var gotErr error
			ctx := WithWaiting(t.Context(), func() { gotUp = true }, func(answered bool, err error) {
				gotOver, gotAns, gotErr = true, answered, err
			})
			_, _, _ = (&Authorizer{}).Authorize(ctx, peer, proto.Interaction{
				ID:        "ix-wait",
				Resumable: true,
				ExpiresAt: time.Now().Add(time.Hour),
			}, "")
			if gotUp != tc.wantUp || !gotOver || gotAns != tc.wantAns || errors.Is(gotErr, ErrDisconnected) != tc.wantDisc {
				t.Fatalf("callbacks: up=%v over=%v ans=%v err=%v", gotUp, gotOver, gotAns, gotErr)
			}
		})
	}
}
