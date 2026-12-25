package socketflow

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
)

func TestTerminalQueueOverflowIsPerView(t *testing.T) {
	var counters Counters
	q := NewTerminalQueue(2, 100, &counters)
	q.Open("a")
	q.Open("b")
	if got := q.Push("a", []byte("a1")); got != FrameAdmitted {
		t.Fatalf("a1 admission = %v", got)
	}
	if got := q.Push("b", []byte("b1")); got != FrameAdmitted {
		t.Fatalf("b1 admission = %v", got)
	}
	if got := q.Push("a", []byte("a2")); got != FrameOverflow {
		t.Fatalf("a2 admission = %v, want overflow", got)
	}
	if got := q.Push("a", []byte("late")); got != FrameRejected {
		t.Fatalf("late a admission = %v, want rejection", got)
	}
	if got, ok := q.Pop(); !ok || string(got) != "b1" {
		t.Fatalf("remaining frame = %q, %v; want b1", got, ok)
	}
	snapshot := counters.Snapshot()
	if snapshot.TerminalViewAbortsTotal != 1 || snapshot.TerminalFramesDroppedTotal != 2 || snapshot.DropSlowTotal != 0 {
		t.Fatalf("unexpected counters %+v", snapshot)
	}
	q.Open("a")
	if got := q.Push("a", []byte("whole")); got != FrameAdmitted {
		t.Fatalf("resynchronized view admission = %v", got)
	}
	q.CloseView("a")
	if frames, _ := q.Depth(); frames != 0 {
		t.Fatalf("closed view retained %d frames", frames)
	}
}

func TestTerminalFloodAndConcurrentControl(t *testing.T) {
	var counters Counters
	q := NewTerminalQueue(4, 4096, &counters)
	control := make(chan []byte, 512)
	q.Open("view")
	for i := 0; i < 4000; i++ {
		if q.Push("view", []byte{byte(i)}) == FrameOverflow {
			q.Open("view") // a later whole-frame replay restarts the view
		}
		if i%40 == 0 {
			select {
			case control <- []byte{byte(i)}:
			default:
				t.Fatal("terminal flood exhausted the independent control queue")
			}
		}
	}
	if len(control) != 100 {
		t.Fatalf("control frames = %d, want 100", len(control))
	}
	if counters.Snapshot().TerminalViewAbortsTotal == 0 {
		t.Fatal("the bounded terminal lane never yielded")
	}
	if counters.Snapshot().DropSlowTotal != 0 {
		t.Fatal("terminal flood closed the control connection")
	}
}

func TestTerminalQueueConcurrentClose(t *testing.T) {
	q := NewTerminalQueue(4, 128, nil)
	q.Open("view")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 1000 {
				if q.Push("view", []byte{byte(i)}) == FrameOverflow {
					q.Open("view")
				}
			}
		}()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 1000 {
				q.Pop()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		q.Close()
	}()
	close(start)
	wg.Wait()
	if frames, bytes := q.Depth(); frames != 0 || bytes != 0 {
		t.Fatalf("closed queue retained %d frames and %d bytes", frames, bytes)
	}
	if got := q.Push("view", []byte("late")); got != FrameRejected {
		t.Fatalf("push after close = %v", got)
	}
}

func TestCountersConcurrentExactTotals(t *testing.T) {
	var counters Counters
	const goroutines = 64
	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			counters.NoteDropSlow()
			counters.NoteFullAbort()
		}()
	}
	wg.Wait()
	got := counters.Snapshot()
	if got.DropSlowTotal != goroutines || got.FullAbortTotal != goroutines {
		t.Fatalf("counter totals = %+v", got)
	}
}

func TestTerminalQueueOversizedSingleFrame(t *testing.T) {
	q := NewTerminalQueue(1, 4, nil)
	q.Open("view")
	if got := q.Push("view", []byte("large-whole-frame")); got != FrameAdmitted {
		t.Fatalf("single whole frame = %v", got)
	}
	if got := q.Push("view", []byte("next")); got != FrameOverflow {
		t.Fatalf("next frame = %v, want overflow", got)
	}
	if frames, bytes := q.Depth(); frames != 0 || bytes != 0 {
		t.Fatalf("overflow retained %d frames, %d bytes", frames, bytes)
	}
}

func TestTerminalQueueConcurrentOverflowAccounting(t *testing.T) {
	var counters Counters
	q := NewTerminalQueue(1, 1024, &counters)
	const views = 32
	var admitted atomic.Uint64
	var wg sync.WaitGroup
	for i := range views {
		view := string(rune('a' + i))
		q.Open(view)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				switch q.Push(view, []byte("x")) {
				case FrameAdmitted:
					admitted.Add(1)
				case FrameOverflow:
					return
				case FrameRejected:
					t.Errorf("open view was rejected")
					return
				}
			}
		}()
	}
	wg.Wait()
	got := counters.Snapshot()
	if got.TerminalViewAbortsTotal != views || got.TerminalFramesDroppedTotal != views+admitted.Load() {
		t.Fatalf("totals = %+v, admitted = %d", got, admitted.Load())
	}
}

func encodedFrame(seq int, size int) []byte {
	b := make([]byte, size)
	binary.BigEndian.PutUint32(b, uint32(seq))
	return b
}
