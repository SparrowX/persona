//go:build unix

package tuisubmit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func (f *inputFixture) ownerAtHub(id, token string, hub time.Time) []byte {
	f.t.Helper()
	m := map[string]any{"client_msg_id": id, "uuid": token, "sent_at": time.Now(), "type": "user", "message": map[string]any{"content": id}}
	if !hub.IsZero() {
		m["hub_input_at"] = hub
	}
	line, _ := json.Marshal(m)
	if err := AcceptInput(f.journal, line); err != nil {
		f.t.Fatal(err)
	}
	return line
}

func (f *inputFixture) stopAtHub(h time.Time) {
	f.t.Helper()
	if err := StopInputsAtHub(f.journal, time.Now(), h); err != nil {
		f.t.Fatal(err)
	}
}

func TestTUIMixedStops(t *testing.T) {
	f := newInputFixture(t)
	j := f.open()
	h := time.Now().Add(5 * time.Second)
	f.stopAtHub(h)
	f.stop()
	line := f.ownerAtHub("old", "one", h.Add(-time.Second))
	_, send, err := j.StageLine(line, f.session, InputPane{}, false)
	if send || !errors.Is(err, ErrInputStopped) {
		t.Fatalf("old input after paired then legacy stop: send=%v err=%v", send, err)
	}
}

func TestTUIMixedStopsRecovery(t *testing.T) {
	f := newInputFixture(t)
	h := time.Now().Add(-5 * time.Second)
	f.stopAtHub(h)
	f.ownerAtHub("pending", "one", h.Add(-time.Second))
	lines, _, err := f.openAndClose()
	if err != nil || len(lines) != 0 {
		t.Fatalf("first recovery: %d %v", len(lines), err)
	}
	f.stop()
	f.ownerAtHub("delayed", "two", h.Add(-time.Second))
	f.want(f.recover(true), "cancelled pending, cancelled delayed")
}

func (f *inputFixture) openAndClose() ([][]byte, []devicewire.ModelInputReport, error) {
	j := f.open()
	defer j.Close()
	return j.Recover(f.t.Context())
}

type fallbackBuffer struct{ bytes.Buffer }

func (*fallbackBuffer) Close() error { return nil }

func TestTUILegacyFallback(t *testing.T) {
	f := newInputFixture(t)
	j := f.open()
	old := f.ownerAtHub("old", "one", time.Time{})
	f.stopAtHub(time.Now())
	fresh := f.ownerAtHub("fresh", "two", time.Time{})
	sink := new(fallbackBuffer)
	lines := make(chan []byte, 1)
	lines <- fresh
	close(lines)
	var notice error
	var reports []devicewire.ModelInputReport
	s := NewSubmitter(j, f.journal, InputPane{}).Telling(io.Discard, func(r []devicewire.ModelInputReport) { reports = append(reports, r...) }, func(err error, _ int) { notice = err })
	s.ForwardFallback(t.Context(), sink, [][]byte{old}, lines)
	if !bytes.Equal(sink.Bytes(), fresh) || !errors.Is(notice, ErrInputStopped) || len(reports) != 1 || reports[0].State != tuiInputCancelled {
		t.Fatalf("old forwarded=%v fresh forwarded=%v", bytes.Contains(sink.Bytes(), old), bytes.Contains(sink.Bytes(), fresh))
	}
}

func TestTUIStaleCopyAfterResend(t *testing.T) {
	f := newInputFixture(t)
	h := time.Now().Add(5 * time.Second)
	f.stopAtHub(h)
	j := f.open()
	stage := func(token string, at time.Time) bool {
		line := f.ownerAtHub("A", token, at)
		_, send, err := j.StageLine(line, f.session, InputPane{}, false)
		if err != nil && !errors.Is(err, ErrInputStopped) {
			t.Fatal(err)
		}
		return send
	}
	if stage("first", h.Add(-time.Second)) {
		t.Fatal("first admitted")
	}
	f.reports("cancelled A")
	fresh := h.Add(time.Second)
	if !stage("new", fresh) {
		t.Fatal("resend blocked")
	}
	if stage("delayed-old", h.Add(-time.Second)) {
		t.Fatal("old copy admitted")
	}
	if stage("new-copy", fresh) {
		t.Fatal("same new receipt admitted twice across delayed old copy")
	}
}

func TestTUIBrokenMark(t *testing.T) {
	f := newInputFixture(t)
	h := time.Now().Add(-365 * 24 * time.Hour)
	f.stopAtHub(h)
	if err := os.WriteFile(f.journal+".stop-hub", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	line := f.ownerAtHub("new", "one", time.Now())
	j := f.open()
	_, send, err := j.StageLine(line, f.session, InputPane{}, false)
	if !send || err != nil {
		t.Errorf("unreadable cutoff reported as a user stop one year later: send=%v err=%v", send, err)
	}
	now := time.Now()
	f.stopAtHub(now)
	late := f.ownerAtHub("late", "two", now.Add(-time.Second))
	if _, send, err := j.StageLine(late, f.session, InputPane{}, false); send || !errors.Is(err, ErrInputStopped) {
		t.Fatalf("replacement cutoff: %v %v", send, err)
	}

}

func TestTUIResendPasteCount(t *testing.T) {
	f := newInputFixture(t)
	h := time.Now()
	f.stopAtHub(h)
	j := f.open()
	pastes := 0
	s := NewSubmitter(j, f.journal, InputPane{}).Typing(t.TempDir(), func(context.Context, string) error {
		pastes++
		return nil
	}, func() string { return f.session }).Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(error, int) {})
	submit := func(token string, stamp time.Time) {
		line := f.ownerAtHub("A", token, stamp)
		err := s.Submit(t.Context(), line, 1, false)
		if stamp.After(h) && err != nil || !stamp.After(h) && !errors.Is(err, ErrInputStopped) {
			t.Fatalf("token=%s result=%v", token, err)
		}
	}
	old, fresh := h.Add(-time.Second), h.Add(time.Second)
	submit("initial", old)
	f.reports("cancelled A")
	submit("resend", fresh)
	submit("stale-copy", old)
	submit("same-resend", fresh)
	if pastes != 1 {
		t.Fatalf("one new hub receipt, paste callbacks=%d", pastes)
	}
}

func TestTUIOlderAttemptCannotReplaceAccepted(t *testing.T) {
	f := newInputFixture(t)
	h := time.Now()
	f.stopAtHub(h)
	f.ownerAtHub("A", "new", h.Add(time.Second))
	old := f.ownerAtHub("A", "old", h.Add(-time.Second))
	j := f.open()
	if _, send, _ := j.StageLine(old, f.session, InputPane{}, false); send {
		t.Fatal("typed stale input")
	}
	j.Close()
	f.want(f.recover(true), "replay A")
}

func TestTUIStaleSettlement(t *testing.T) {
	f := newInputFixture(t)
	h := time.Now()
	f.stopAtHub(h)
	j := f.open()
	fresh := f.ownerAtHub("A", "new", h.Add(time.Second))
	if _, send, err := j.StageLine(fresh, f.session, InputPane{}, false); !send || err != nil {
		t.Fatal(send, err)
	}
	old := f.ownerAtHub("A", "old", h.Add(-time.Second))
	if reports, err := j.Settle([][]byte{old}); err != nil || len(reports) != 0 || j.inputs[0].Status != "" {
		t.Fatalf("old settlement changed active send: %v %v", reports, err)
	}
}
