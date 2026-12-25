package termhost

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/host"
)

func TestFrameGateBackpressureCounters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var counters gateCounters
		stop := make(chan struct{})
		gate := newFrameGateWithCounters(stop, func(host.Frame) {}, &counters)
		gate.pending = &queuedFrame{Frame: host.Frame{Data: strings.Repeat("x", replayLimit)}}
		done := make(chan struct{})
		go func() {
			gate.Put(host.Frame{Data: "eA=="})
			close(done)
		}()
		synctest.Wait()
		if got := counters.backlog.Load(); got != 1 {
			t.Fatalf("backlog waits = %d, want 1", got)
		}
		close(stop)
		<-done
		if got := counters.backlog.Load(); got != 1 {
			t.Fatalf("one wait episode was counted %d times", got)
		}
	})
}

func TestFrameGateRefreshCounter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var counters gateCounters
		gate := newFrameGateWithCounters(make(chan struct{}), func(host.Frame) {}, &counters)
		gate.busy = true
		gate.setRefresh(func() {})
		gate.Put(host.Frame{Data: strings.Repeat("x", gateBudget+1)})
		synctest.Wait()
		if got := counters.refresh.Load(); got != 1 {
			t.Fatalf("pending refreshes = %d, want 1", got)
		}
		if got := counters.backlog.Load(); got != 0 {
			t.Fatalf("refresh unexpectedly recorded a blocked Put: %d", got)
		}
	})
}
