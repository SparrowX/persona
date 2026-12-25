//go:build unix

package tuisubmit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

func interruptAtHub(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := tuisubmit.StopInputsAtHub(path, time.Now(), at); err != nil {
		t.Fatal(err)
	}
}

func orderedLine(t *testing.T, path, id, token string, local, hub time.Time) []byte {
	t.Helper()
	p := map[string]any{"client_msg_id": id, "uuid": token, "sent_at": local}
	if !hub.IsZero() {
		p["hub_input_at"] = hub
	}
	raw, _ := json.Marshal(p)
	if err := tuisubmit.AcceptInput(path, raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func orderJournal(t *testing.T, path string) *tuisubmit.InputJournal {
	t.Helper()
	j, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func TestTUIStopOrderRecovery(t *testing.T) {
	for _, skew := range []time.Duration{-5 * time.Second, 5 * time.Second} {
		t.Run(skew.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.json")
			local := time.Now()
			hub := local.Add(skew)
			interruptAtHub(t, path, hub)
			interruptAtHub(t, path, hub.Add(-time.Second))
			orderedLine(t, path, "before", "a", time.Now(), hub)
			after := orderedLine(t, path, "after", "b", local.Add(-time.Second), hub.Add(time.Nanosecond))
			for range 2 {
				j := orderJournal(t, path)
				lines, out, err := j.Recover(t.Context())
				if err != nil || len(lines) != 1 || !bytes.Equal(lines[0], after) || len(out) != 1 || out[0].ClientMsgID != "before" || out[0].State != devicewire.ModelInputCancelled {
					t.Fatalf("replay=%q reports=%v error=%v", lines, out, err)
				}
				j.Close()
			}
		})
	}
}

func TestTUIStopOrderResend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	j := orderJournal(t, path)
	hub := time.Now().Add(-5 * time.Second)
	interruptAtHub(t, path, hub)
	line := orderedLine(t, path, "same", "first", time.Now(), hub.Add(-time.Second))
	if _, send, err := j.StageLine(line, "", tuisubmit.InputPane{}, false); send || !errors.Is(err, tuisubmit.ErrInputStopped) {
		t.Fatalf("original sent=%v err=%v", send, err)
	}
	j.Close()
	if _, err := tuisubmit.FlushInputReports(t.Context(), path, func(context.Context, devicewire.ModelInputReport) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j = orderJournal(t, path)
	line = orderedLine(t, path, "same", "new", time.Now(), hub.Add(time.Second))
	for _, want := range []bool{true, false} {
		if _, send, err := j.StageLine(line, "", tuisubmit.InputPane{}, false); send != want || err != nil {
			t.Fatalf("resend sent=%v err=%v", send, err)
		}
	}
}

func TestTUIStopOrderCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	j := orderJournal(t, path)
	hub := time.Now().Add(time.Hour)
	interruptAtHub(t, path, hub)
	for _, tc := range []struct {
		id        string
		local, at time.Time
		want      bool
	}{
		{"legacy-before", time.Now().Add(-time.Second), time.Time{}, false},
		{"legacy-after", time.Now(), time.Time{}, true},
		{"ordered", time.Now(), hub.Add(-time.Second), false},
		{"legacy-stop", time.Now(), hub.Add(time.Second), false},
	} {
		line := orderedLine(t, path, tc.id, tc.id, tc.local, tc.at)
		if tc.id == "legacy-stop" {
			interruptAtHub(t, path, time.Time{})
		}
		if _, send, err := j.StageLine(line, "", tuisubmit.InputPane{}, false); send != tc.want || !tc.want && !errors.Is(err, tuisubmit.ErrInputStopped) {
			t.Errorf("%s sent=%v err=%v", tc.id, send, err)
		}
	}
}

func TestTUIStopOrderFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	j := orderJournal(t, path)
	hub := time.Now().Add(-time.Minute)
	interruptAtHub(t, path, hub)
	old := orderedLine(t, path, "old", "a", time.Now(), hub.Add(-time.Second))
	fresh := orderedLine(t, path, "new", "b", time.Now(), hub.Add(time.Second))
	var typed bytes.Buffer
	var notice error
	var reports []devicewire.ModelInputReport
	submitter := tuisubmit.NewSubmitter(j, path, tuisubmit.InputPane{}).Telling(io.Discard, func(r []devicewire.ModelInputReport) { reports = append(reports, r...) }, func(err error, _ int) { notice = err })
	lines := make(chan []byte, 1)
	lines <- fresh
	close(lines)
	submitter.ForwardFallback(t.Context(), orderWriter{&typed}, [][]byte{old}, lines)
	if !bytes.Equal(typed.Bytes(), fresh) || !errors.Is(notice, tuisubmit.ErrInputStopped) || len(reports) != 1 || reports[0].State != devicewire.ModelInputCancelled {
		t.Fatalf("typed=%s notice=%v reports=%v", typed.String(), notice, reports)
	}
}

type orderWriter struct{ *bytes.Buffer }

func (orderWriter) Close() error { return nil }
