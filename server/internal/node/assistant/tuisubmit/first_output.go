package tuisubmit

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"
)

// Only the serial transcript reader writes readAt and closes ready. The
// submitter checks read at the short deadline without taking the reader lock.
type firstOutput struct {
	marker string
	read   atomic.Bool
	readAt time.Time
	ready  chan struct{}
}

func (t *Translator) observePrompt(line []byte, r *tuiRow) {
	p := t.pending.Load()
	if p == nil || p.read.Load() || r.Meta {
		return
	}
	var row tuiDeliveryRow
	if json.Unmarshal(line, &row) == nil && row.modelLine(p.marker) != "" {
		p.readAt = row.Timestamp
		p.read.Store(true)
	}
}

func (t *Translator) releasePrompt(at time.Time) {
	p := t.pending.Load()
	if p == nil || !p.read.Load() || (!at.IsZero() && at.Before(p.readAt)) {
		return
	}
	if t.pending.CompareAndSwap(p, nil) {
		close(p.ready)
	}
}

func (t *Translator) waitForOutput(ctx context.Context, confirmed time.Time, inputs <-chan []byte, queued *[][]byte) {
	p := t.pending.Load()
	if p == nil {
		return
	}
	drain := func(line []byte) bool {
		if queued != nil {
			*queued = append(*queued, line)
		}
		if _, ok := ownedInput(line); !ok {
			t.pending.CompareAndSwap(p, nil)
			return true
		}
		return false
	}
	// Give the watcher one confirmation window (12 polls) to find the
	// matching prompt. A resumed or rewritten file can hide it entirely.
	timer := time.NewTimer(time.Until(confirmed.Add(defaultConfig().window)))
	defer timer.Stop()
	for phase1 := true; phase1; {
		select {
		case <-p.ready:
			return
		case <-ctx.Done():
			return
		case line, ok := <-inputs:
			if !ok {
				inputs = nil
				continue
			}
			if drain(line) {
				return
			}
		case <-timer.C:
			phase1 = false
		}
	}
	if p.read.Load() {
		// A known model read can be followed by a long thinking step.
		// Both bounds run from confirmation, even if the next input arrives late.
		timer.Reset(time.Until(confirmed.Add(30 * time.Second)))
		for {
			select {
			case <-p.ready:
				return
			case <-ctx.Done():
				return
			case line, ok := <-inputs:
				if !ok {
					inputs = nil
					continue
				}
				if drain(line) {
					return
				}
			case <-timer.C:
				t.pending.CompareAndSwap(p, nil)
				return
			}
		}
	}
	t.pending.CompareAndSwap(p, nil)
}
