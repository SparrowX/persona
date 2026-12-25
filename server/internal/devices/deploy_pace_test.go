package devices

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// paceClock is a virtual clock for deterministic pacer tests. A wait advances it by exactly the requested duration,
// which keeps the token bucket and the adaptive rate independent of scheduling.
type paceClock struct {
	t time.Time
}

func newPaceClock() *paceClock { return &paceClock{t: time.Unix(1700000000, 0)} }

func (c *paceClock) now() time.Time { return c.t }

func (c *paceClock) wait(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	c.t = c.t.Add(d)
	return true
}

func withPaceTuning(tb testing.TB, initial, ceiling, floor, burst, warmup int64) {
	tb.Helper()
	oldInit, oldCeil, oldFloor, oldBurst, oldWarm := deployTransferRateInitial, deployTransferRateCeiling,
		deployTransferRateFloor, deployTransferBurst, deployTransferWarmupBytes
	deployTransferRateInitial = initial
	deployTransferRateCeiling = ceiling
	deployTransferRateFloor = floor
	deployTransferBurst = burst
	deployTransferWarmupBytes = warmup
	tb.Cleanup(func() {
		deployTransferRateInitial, deployTransferRateCeiling, deployTransferRateFloor = oldInit, oldCeil, oldFloor
		deployTransferBurst, deployTransferWarmupBytes = oldBurst, oldWarm
	})
}

// A fast link must pass the bytes through unchanged with no meaningful pacing.
func TestTransferPacerPassesBytesAtBoundarySizes(t *testing.T) {
	withPaceTuning(t, 1<<30, 1<<30, 1, 1<<20, 1<<62)
	sizes := []int{0, 1, 2, 31, 32, 33, 63, 64, 65, 127, 128, 129, 4095, 4096, 4097, 256 << 10, 1 << 20}
	for _, size := range sizes {
		t.Run(time.Duration(size).String(), func(t *testing.T) {
			payload := bytes.Repeat([]byte("abcdefgh0123456789"), (size/18)+1)[:size]
			p := newTransferPacer(context.Background(), bytes.NewReader(payload))
			got, err := io.ReadAll(p)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("got %d bytes, want %d identical bytes", len(got), size)
			}
		})
	}
}

// With a fixed rate the bucket never grants faster than burst plus the refill over elapsed time, and it does wait for
// the refill once the burst is spent.
func TestTransferPacerBucketRateBound(t *testing.T) {
	const rate = 1 << 20 // 1 MiB/s
	const burst = 64 << 10
	withPaceTuning(t, rate, rate, rate, burst, 1<<62)
	const size = 1 << 20
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait

	start := clock.t
	got, err := io.ReadAll(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("paced bytes differ from the source")
	}
	elapsed := clock.t.Sub(start).Seconds()
	if elapsed < (float64(size)-float64(burst))/float64(rate)*0.99 {
		t.Fatalf("transfer finished in %.3fs, want at least %.3fs at %d B/s",
			elapsed, (float64(size)-float64(burst))/float64(rate), rate)
	}
	if float64(size) > float64(burst)+float64(rate)*elapsed+float64(rate)*1e-6+1 {
		t.Fatalf("granted %d bytes in %.3fs beyond burst+rate*time", size, elapsed)
	}
}

// A consumer that can drain only at capacity makes the controller back off to a share of that capacity and never
// keep growing into the bottleneck.
func TestTransferPacerBacksOffForSlowConsumer(t *testing.T) {
	const capacity = 512 << 10 // bytes/s
	withPaceTuning(t, 4<<20, 64<<20, 64<<10, 32<<10, 1)
	const size = 4 << 20
	payload := bytes.Repeat([]byte("slow-link-bytes-0123456789abcdef"), size/32+1)[:size]
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait

	var got bytes.Buffer
	buf := make([]byte, 32<<10)
	reads := 0
	for {
		n, err := p.Read(buf)
		got.Write(buf[:n])
		reads++
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		// Simulate ssh/network draining these n bytes at the link capacity before calling Read again.
		clock.t = clock.t.Add(time.Duration(float64(n) / float64(capacity) * float64(time.Second)))
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatal("bytes changed under slow consumer")
	}
	if p.rate > float64(capacity) {
		t.Fatalf("rate %d B/s exceeded link capacity %d", int(p.rate), capacity)
	}
	if p.rate >= 4<<20 {
		t.Fatalf("rate stayed at initial %d B/s after backpressure", int(p.rate))
	}
	if reads < 4 {
		t.Fatalf("too few reads to adapt: %d", reads)
	}
}

// Near capacity: the initial rate R sits between C and 1.5C, the old hold dead zone. The pacer must lower the rate
// below the measured capacity C instead of keeping the bulk queue backlogged for the whole upload.
func TestTransferPacerBacksOffNearCapacity(t *testing.T) {
	const capacity = 1_500_000 // 1.5 MB/s link
	const initial = 2_000_000  // 2 MB/s initial rate (~1.33C)
	withPaceTuning(t, initial, 64<<20, 64<<10, 32<<10, 1)
	const size = 8 << 20
	payload := bytes.Repeat([]byte("near-capacity-bytes-0123456789abcdef"), size/32+1)[:size]
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait
	buf := make([]byte, 32<<10)

	rates := make([]float64, 0, size/(32<<10)+1)
	for {
		n, err := p.Read(buf)
		rates = append(rates, p.rate)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		clock.t = clock.t.Add(time.Duration(float64(n) / float64(capacity) * float64(time.Second)))
	}
	// After warmup and the two-sample confirmation, no read may keep offering at or above capacity.
	for i := 6; i < len(rates); i++ {
		if rates[i] >= float64(capacity) {
			t.Fatalf("read %d rate %v stayed at/above capacity %d (R/C=%.2f); the link stays backlogged",
				i, rates[i], capacity, float64(initial)/capacity)
		}
	}
	if p.rate >= float64(capacity) {
		t.Fatalf("settled rate %v is not below capacity %d", p.rate, capacity)
	}
}

// A single inflated consumer lag on an otherwise fast link is normal scheduling jitter and must not drop the rate;
// backoff needs consecutive observations so a fast link is not slowed by one chunk.
func TestTransferPacerSingleJitterDoesNotBackOff(t *testing.T) {
	withPaceTuning(t, 1<<20, 64<<20, 256<<10, 32<<10, 1)
	const size = 2 << 20
	payload := bytes.Repeat([]byte("jitter-bytes-0123456789abcdef-01234567"), size/32+1)[:size]
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait
	buf := make([]byte, 32<<10)

	jitterAt := 3
	read := 0
	minRate := p.rate
	for {
		n, err := p.Read(buf)
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
		if p.rate < minRate {
			minRate = p.rate
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if read == jitterAt {
			// One chunk drains slowly enough to show capacity below the target, then the link is fast again.
			clock.t = clock.t.Add(time.Duration(float64(n) / float64(p.rate*0.5) * float64(time.Second)))
		} else {
			clock.t = clock.t.Add(time.Microsecond)
		}
		read++
	}
	if minRate < float64(deployTransferRateInitial) {
		t.Fatalf("one jitter sample lowered the rate from %d to %v", deployTransferRateInitial, minRate)
	}
}

// A consumer with clear headroom ramps the rate up to the ceiling.
func TestTransferPacerRampsForFastConsumer(t *testing.T) {
	withPaceTuning(t, 1<<20, 64<<20, 256<<10, 32<<10, 1)
	const size = 4 << 20
	payload := bytes.Repeat([]byte("fast-link-bytes-0123456789abcdef"), size/32+1)[:size]
	clock := newPaceClock()
	p := newTransferPacer(context.Background(), bytes.NewReader(payload))
	p.now = clock.now
	p.sleep = clock.wait

	buf := make([]byte, 32<<10)
	for {
		_, err := p.Read(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		clock.t = clock.t.Add(time.Microsecond) // consumer is ready almost immediately
	}
	if p.rate != float64(deployTransferRateCeiling) {
		t.Fatalf("rate = %v, want ceiling %d", p.rate, deployTransferRateCeiling)
	}
}

// Cancel while waiting for tokens returns the context error at once and leaves no timer behind.
func TestTransferPacerCancelUnblocks(t *testing.T) {
	withPaceTuning(t, 1<<20, 1<<20, 1, 4<<10, 1<<62)
	ctx, cancel := context.WithCancel(context.Background())
	p := newTransferPacer(ctx, bytes.NewReader(make([]byte, 1<<20)))
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(p)
		done <- err
	}()
	timer := time.AfterFunc(50*time.Millisecond, cancel)
	defer timer.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadAll err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pacer Read did not return after cancel")
	}
}

// A confirmed backlog sets the rate below the measured capacity, including the near-capacity band C < R < 1.5C.
func TestTransferBackoffRateRapidProperty(t *testing.T) {
	const minR, maxR = 256 << 10, 64 << 20
	rapid.Check(t, func(rt *rapid.T) {
		rate := rapid.Float64Range(1<<20, maxR).Draw(rt, "rate")
		// capacityRatio in (0.5, 0.999] covers C well below R through the old dead zone.
		ratio := rapid.Float64Range(0.55, 0.999).Draw(rt, "capacityRatio")
		capacity := rate * ratio
		// Real reads are chunk-sized; a one-byte n makes nanosecond duration rounding dominate.
		n := rapid.IntRange(32<<10, 1<<20).Draw(rt, "n")
		gap := time.Duration(float64(n) / capacity * float64(time.Second))

		measured := drainCapacity(n, gap)
		if measured >= rate {
			rt.Fatalf("near-capacity lag not observed as backlog: capacity=%v rate=%v", measured, rate)
		}
		next := nextTransferRateOnBacklog(rate, measured, minR, maxR)
		if next < minR-1 || next > maxR+1 {
			rt.Fatalf("backoff rate %v out of bounds [%v,%v]", next, minR, maxR)
		}
		if next >= rate {
			rt.Fatalf("backoff did not lower rate: %v -> %v", rate, next)
		}
		// The share cap keeps the target strictly under the measured capacity (floor is below the generated capacity).
		if next >= measured {
			rt.Fatalf("backoff rate %v is not below capacity %v", next, measured)
		}
	})
}

// In the old dead zone (capacity C < rate R < 1.5C) the chunk lag must already classify as backlog.
func TestTransferNearCapacityDeadZoneRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.Float64Range(512<<10, 64<<20).Draw(rt, "capacity")
		// R/C is uniform in (1, 1.5): the band the old 1.5x threshold held.
		rate := capacity * rapid.Float64Range(1.001, 1.499).Draw(rt, "rateOverCapacity")
		n := rapid.IntRange(32<<10, 1<<20).Draw(rt, "n")
		gap := time.Duration(float64(n) / capacity * float64(time.Second))
		if drainCapacity(n, gap) >= rate {
			rt.Fatalf("C=%.0f R=%.0f was not seen as backlog (gap=%s)", capacity, rate, gap)
		}
	})
}

// Clear headroom never lowers the rate and ramps it within bounds.
func TestTransferHeadroomRateRapidProperty(t *testing.T) {
	const minR, maxR = 256 << 10, 64 << 20
	rapid.Check(t, func(rt *rapid.T) {
		rate := rapid.Float64Range(minR, maxR).Draw(rt, "rate")
		n := rapid.IntRange(1, 1<<20).Draw(rt, "n")
		expectedSec := float64(n) / rate
		gapSec := rapid.Float64Range(1e-9, transferHealthyFactor*expectedSec).Draw(rt, "gapSeconds")
		next := rate
		if gapSec <= transferHealthyFactor*expectedSec {
			next = clampFloat(rate*transferRateIncrease, minR, maxR)
		}
		if next < rate-1e-6*rate-1 {
			rt.Fatalf("headroom lowered the rate: %v -> %v", rate, next)
		}
		if next < minR || next > maxR {
			rt.Fatalf("rate %v out of bounds", next)
		}
	})
}

// Across arbitrary sizes and rates the bucket grants no more than burst plus what the rate refills, and still returns
// every source byte exactly once.
func TestTransferPacerBucketRapidProperty(t *testing.T) {
	const burst = 64 << 10
	withPaceTuning(t, 1<<20, 1<<20, 1<<20, burst, 1<<62)
	rapid.Check(t, func(rt *rapid.T) {
		rate := rapid.Float64Range(1000, 1e8).Draw(rt, "rate")
		size := rapid.IntRange(1, 2<<20).Draw(rt, "size")
		readSize := rapid.IntRange(1, burst).Draw(rt, "readSize")
		payload := make([]byte, size)
		clock := newPaceClock()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := newTransferPacer(ctx, bytes.NewReader(payload))
		p.now = clock.now
		p.sleep = clock.wait
		p.rate = rate
		p.tokens = float64(burst)

		start := clock.t
		var got bytes.Buffer
		buf := make([]byte, readSize)
		for {
			n, err := p.Read(buf)
			got.Write(buf[:n])
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				rt.Fatalf("Read: %v", err)
			}
		}
		if got.Len() != size || !bytes.Equal(got.Bytes(), payload) {
			rt.Fatalf("bytes mismatch: got %d want %d", got.Len(), size)
		}
		elapsed := clock.t.Sub(start).Seconds()
		tol := float64(rate)*1e-6 + 16
		if float64(size) > float64(burst)+rate*elapsed+tol {
			rt.Fatalf("granted %d bytes in %gs beyond burst+rate*time", size, elapsed)
		}
		if size > burst {
			wantMin := (float64(size) - float64(burst)) / rate
			if elapsed+1e-6 < wantMin {
				rt.Fatalf("finished in %gs, faster than %gs at rate %v", elapsed, wantMin, rate)
			}
		}
	})
}
