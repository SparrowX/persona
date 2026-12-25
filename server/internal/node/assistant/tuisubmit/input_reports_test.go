//go:build unix

package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestTUIReportedUnconfirmedIsNotOfferedAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	inputs := []tuiPendingInput{
		{ID: "uncertain", Token: "marker", Status: tuiInputUnconfirmed, Sent: time.Now()},
		{ID: "still-unreported", Token: "other-marker", Status: tuiInputUnconfirmed, Sent: time.Now()},
	}
	writeReportFixture(t, path, inputs)
	retryLater := errors.New("hub temporarily unavailable")
	var reported []string
	send := func(_ context.Context, proof devicewire.ModelInputReport) error {
		reported = append(reported, string(proof.ClientMsgID))
		if len(reported) == 2 {
			return retryLater
		}
		return nil
	}
	if notice, err := FlushInputReports(t.Context(), path, send); !notice || !errors.Is(err, retryLater) {
		t.Fatalf("first flush: notice %v, error %v", notice, err)
	}
	if notice, err := FlushInputReports(t.Context(), path, send); !notice || err != nil {
		t.Fatalf("retry flush: notice %v, error %v", notice, err)
	}
	if notice, err := FlushInputReports(t.Context(), path, send); notice || err != nil {
		t.Fatalf("flush after both acks: notice %v, error %v", notice, err)
	}
	if want := []string{"uncertain", "still-unreported", "still-unreported"}; !slices.Equal(reported, want) {
		t.Fatalf("sent %v, want %v", reported, want)
	}
}

func TestTUIReportAckDoesNotEraseLaterRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	in := tuiPendingInput{ID: "later-read", Token: "marker", Status: tuiInputUnconfirmed, Sent: time.Now()}
	writeReportFixture(t, path, []tuiPendingInput{in})
	ack := func(_ context.Context, _ devicewire.ModelInputReport) error { return nil }
	if notice, err := FlushInputReports(t.Context(), path, ack); !notice || err != nil {
		t.Fatalf("initial unconfirmed report: notice %v, error %v", notice, err)
	}
	in.Status, in.ModelLine = tuiInputRead, "native-user-line"
	writeReportFixture(t, path, []tuiPendingInput{in})
	var reported []devicewire.ModelInputReport
	send := func(_ context.Context, proof devicewire.ModelInputReport) error {
		reported = append(reported, proof)
		return nil
	}
	if notice, err := FlushInputReports(t.Context(), path, send); notice || err != nil {
		t.Fatalf("read report: notice %v, error %v", notice, err)
	}
	if !slices.Equal(reported, []devicewire.ModelInputReport{in.report()}) {
		t.Fatalf("reported %v, want %v", reported, in.report())
	}
}

func TestTUIInputReportFlushesShareOneRPC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	writeReportFixture(t, path, []tuiPendingInput{{ID: "queued", Status: tuiInputUnconfirmed}})
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	send := func(ctx context.Context, _ devicewire.ModelInputReport) error {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	type result struct {
		notice bool
		err    error
	}
	done := make(chan result, 2)
	flush := func() {
		notice, err := FlushInputReports(t.Context(), path, send)
		done <- result{notice, err}
	}
	go flush()
	select {
	case <-started:
	case first := <-done:
		t.Fatalf("first flush exited before sending: %+v", first)
	case <-time.After(time.Second):
		t.Fatal("first flush did not send")
	}
	go flush()
	close(release)
	first, second := <-done, <-done
	if calls.Load() != 1 || first.notice == second.notice || first.err != nil || second.err != nil {
		t.Fatalf("calls %d, results %+v and %+v", calls.Load(), first, second)
	}
}

func TestTUIInputReportWakeAfterStartup(t *testing.T) {
	dir := t.TempDir()
	writeReportFixture(t, filepath.Join(dir, "initial.json"), []tuiPendingInput{{ID: "first", Status: tuiInputUnconfirmed}})
	ctx, cancel := context.WithTimeout(WithInputReportWake(t.Context()), 3*time.Second)
	type outcome struct {
		session string
		err     error
	}
	results := make(chan outcome, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunInputReports(ctx, dir, func(context.Context, devicewire.ModelInputReport) error { return nil },
			func(session string, _ bool, err error) { results <- outcome{session, err} })
	}()
	defer func() { cancel(); <-done }()
	check := func(want string) {
		t.Helper()
		select {
		case got := <-results:
			if got.session != want || got.err != nil {
				t.Fatalf("report for %s: %+v", want, got)
			}
		case <-ctx.Done():
			t.Fatalf("did not report %s before the periodic scan", want)
		}
	}
	check("initial")
	writeReportFixture(t, filepath.Join(dir, "next.json"), []tuiPendingInput{{ID: "second", Status: tuiInputUnconfirmed}})
	ScheduleInputReport(ctx, "next")
	check("next")
}

func writeReportFixture(t *testing.T, path string, inputs []tuiPendingInput) {
	t.Helper()
	data, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	writeInputFixture(t, path, data)
}
