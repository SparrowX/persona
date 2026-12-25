package devices

import (
	"context"
	"testing"
)

// cyclingReader serves a payload repeatedly through Read only, so the benchmark measures the Read path that os/exec
// uses for ssh stdin rather than bytes.Reader's WriteTo fast path.
type cyclingReader struct {
	data []byte
	pos  int
}

func (r *cyclingReader) Read(p []byte) (int, error) {
	if len(r.data)-r.pos < len(p) {
		r.pos = 0
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

// BenchmarkSSHInstallPacerRead compares one 32 KiB read on the direct source with the paced reader used for every SSH
// install. The paced case uses a rate far above any real link so it measures the wrapper's per-read overhead on a fast
// link rather than throughput shaping. Run with -benchmem to compare MB/s, ns/op and allocations on the exact head.
func BenchmarkSSHInstallPacerRead(b *testing.B) {
	const (
		payloadSize = 32 << 20
		chunk       = 32 << 10
	)
	pattern := []byte("persona-bench-payload-0123456789abcdef")
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = pattern[i%len(pattern)]
	}
	buf := make([]byte, chunk)
	b.ReportAllocs()

	b.Run("baseline_direct", func(b *testing.B) {
		r := &cyclingReader{data: payload}
		b.SetBytes(chunk)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := r.Read(buf); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("paced_fast_link", func(b *testing.B) {
		// Effectively unlimited: the token bucket and adaptive policy run, but no real link is throttled.
		withPaceTuning(b, 1<<40, 1<<40, 1, 1<<20, 128<<10)
		r := &cyclingReader{data: payload}
		p := newTransferPacer(context.Background(), r)
		b.SetBytes(chunk)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := p.Read(buf); err != nil {
				b.Fatal(err)
			}
		}
	})
}
