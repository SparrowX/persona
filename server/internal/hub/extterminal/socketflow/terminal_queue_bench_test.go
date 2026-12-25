package socketflow

import "testing"

func BenchmarkTerminalQueuePushPop(b *testing.B) {
	q := NewTerminalQueue(DefaultTerminalFrames, DefaultTerminalBytes, nil)
	q.Open("view")
	frame := make([]byte, 4096)
	b.ReportAllocs()
	for b.Loop() {
		if got := q.Push("view", frame); got != FrameAdmitted {
			b.Fatalf("admission = %v", got)
		}
		q.Pop()
	}
}
