package socketflow

import (
	"bytes"
	"testing"

	"pgregory.net/rapid"
)

func TestRapidTerminalQueueModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxFrames := rapid.IntRange(1, 8).Draw(rt, "frames")
		maxBytes := rapid.IntRange(32, 128).Draw(rt, "bytes")
		var counters Counters
		q := NewTerminalQueue(maxFrames, maxBytes, &counters)
		views := []string{"a", "b", "c"}
		states := map[string]bool{}
		var model []terminalFrame
		var drops, aborts uint64
		seq := 0
		purge := func(view string) int {
			kept := model[:0]
			n := 0
			for _, f := range model {
				if f.view == view {
					n++
					continue
				}
				kept = append(kept, f)
			}
			model = kept
			return n
		}
		for range rapid.IntRange(1, 120).Draw(rt, "operations") {
			view := views[rapid.IntRange(0, len(views)-1).Draw(rt, "view")]
			switch rapid.IntRange(0, 3).Draw(rt, "operation") {
			case 0:
				q.Open(view)
				purge(view)
				states[view] = true
			case 1:
				seq++
				data := encodedFrame(seq, rapid.IntRange(4, 16).Draw(rt, "size"))
				got := q.Push(view, data)
				want := FrameAdmitted
				if !states[view] {
					want = FrameRejected
				} else if len(model) > 0 && (len(model) >= maxFrames || modelBytes(model)+len(data) > maxBytes) {
					want = FrameOverflow
					drops += uint64(purge(view) + 1)
					aborts++
					states[view] = false
				} else {
					model = append(model, terminalFrame{view: view, data: data})
				}
				if got != want {
					rt.Fatalf("admission = %v, want %v", got, want)
				}
			case 2:
				got, ok := q.Pop()
				if len(model) == 0 {
					if ok {
						rt.Fatalf("empty queue returned %q", got)
					}
				} else {
					if !ok || !bytes.Equal(got, model[0].data) {
						rt.Fatalf("FIFO frame = %q, %v; want %q", got, ok, model[0].data)
					}
					model = model[1:]
				}
			case 3:
				q.CloseView(view)
				purge(view)
				delete(states, view)
			}
			if len(model) > maxFrames || len(model) > 1 && modelBytes(model) > maxBytes {
				rt.Fatalf("model exceeded bounds: %d frames, %d bytes", len(model), modelBytes(model))
			}
			q.mu.Lock()
			if len(q.frames) != len(model) || q.bytes != modelBytes(model) {
				rt.Fatalf("queue depth = %d/%d, model = %d/%d", len(q.frames), q.bytes, len(model), modelBytes(model))
			}
			for i := range model {
				if q.frames[i].view != model[i].view || !bytes.Equal(q.frames[i].data, model[i].data) {
					rt.Fatalf("frame %d differs", i)
				}
			}
			q.mu.Unlock()
			got := counters.Snapshot()
			if got.TerminalFramesDroppedTotal != drops || got.TerminalViewAbortsTotal != aborts {
				rt.Fatalf("counters = %+v, want drops=%d aborts=%d", got, drops, aborts)
			}
		}
	})
}

func modelBytes(frames []terminalFrame) int {
	total := 0
	for _, f := range frames {
		total += len(f.data)
	}
	return total
}
