package previeworigin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/streams"
)

// TestDialStreamPassesTheOpenedMux locks the contract that DialStream dials through the exact
// streams.Mux it opened the stream on. The Hub machine adapter must not read Machine.portStreams()
// again between Open and the dial: if the machine disconnects in that gap the second read is nil and
// the dial error path's Abort panics, while a reconnect hands the dial/abort to a different mux.
func TestDialStreamPassesTheOpenedMux(t *testing.T) {
	first := streams.New(func(string, any) error { return nil })

	var lookups int
	var dialedMux *streams.Mux
	dialErr := errors.New("port dial failed")

	m := OriginMachine{
		Name: func() string { return "test-machine" },
		PortStreams: func() *streams.Mux {
			lookups++
			if lookups == 1 {
				return first
			}
			// The machine disconnects right after the first lookup; a second read returns nil.
			return nil
		},
		DialPortStream: func(_ context.Context, mux *streams.Mux, streamID string, _ int) error {
			dialedMux = mux
			if mux == nil {
				t.Fatal("DialPortStream received a nil mux")
			}
			if mux.Len() != 1 {
				t.Fatalf("mux Len = %d during dial, want 1", mux.Len())
			}
			// Mirror Machine.dialPortStream's failure path, which aborts on the mux it was given.
			mux.Abort(streamID, dialErr)
			return dialErr
		},
	}
	deps := OriginDeps{
		StreamID:    func() string { return "stream-1" },
		MaxStreams:  16,
		DialTimeout: func() time.Duration { return time.Second },
	}

	var rt OriginRuntime
	conn, err := rt.DialStream(deps, context.Background(), context.Background(), m, 4000)
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil {
		t.Fatal("DialStream succeeded, want the dial error")
	}
	if lookups != 1 {
		t.Fatalf("PortStreams called %d times, want exactly 1", lookups)
	}
	if dialedMux != first {
		t.Fatalf("DialPortStream mux = %p, want the first mux %p", dialedMux, first)
	}
	if first.Len() != 0 {
		t.Fatalf("first mux Len = %d after abort, want 0", first.Len())
	}
}
