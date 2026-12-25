package clientoptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/hubttft"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func CheckOwnerInputAndStop(t *testing.T, install func(rpc.Handler), run func(http.ResponseWriter, *http.Request, bool)) {
	t.Helper()
	calls := make(chan json.RawMessage, 2)
	install(func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "session.send" || method == "session.interrupt" {
			calls <- raw
		}
		return map[string]any{"ok": true}, nil
	})
	received := time.Now().Add(-time.Second).UTC()
	for _, stop := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api/v1/sessions/box/s1/messages", strings.NewReader(`{"text":"hello","client_msg_id":"ordered","hub_input_at":"2000-01-01T00:00:00Z"}`))
		r.SetPathValue("sid", "s1")

		w := httptest.NewRecorder()
		before := time.Now()
		if !stop {
			_, r = hubttft.Admitted(r, nil, true, "ordered", received)
		}
		run(w, r, stop)
		if w.Code != 200 {
			t.Fatalf("stop %v: %d %s", stop, w.Code, w.Body)
		}
		var p struct {
			At time.Time `json:"hub_input_at"`
		}
		select {
		case raw := <-calls:
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("missing node call")
		}
		if stop && (p.At.Before(before) || p.At.After(time.Now())) || !stop && !p.At.Equal(received) {
			t.Errorf("stop %v: got %v", stop, p.At)
		}
	}
}

func CheckKeptInputTime(t *testing.T, run http.HandlerFunc, keeps func() []assistantwire.KeepUndeliveredParams) {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/sessions/box/s1/messages", strings.NewReader(`{"text":"hello","client_msg_id":"kept","hub_input_at":"2000-01-01T00:00:00Z"}`))
	r.SetPathValue("sid", "s1")

	received := time.Now().Add(-time.Second).UTC()
	_, r = hubttft.Admitted(r, nil, true, "kept", received)
	w := httptest.NewRecorder()
	run(w, r)
	kept := keeps()
	if w.Code != 202 || len(kept) != 1 || kept[0].Params["hub_input_at"] != received.Format(time.RFC3339Nano) {
		t.Fatalf("status=%d kept=%v", w.Code, kept)
	}
}

func CheckKeptOnStartFailure(t *testing.T, send func(string) *httptest.ResponseRecorder, keeps func() []assistantwire.KeepUndeliveredParams, tries func() int32, next func() proto.MessageSendState, restart func()) {
	t.Helper()
	w := send(`{"text":"check the backup job","client_msg_id":"keep-1"}`)
	var out struct {
		Delivered   string                    `json:"delivered"`
		Undelivered *proto.UndeliveredMessage `json:"undelivered"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusAccepted || out.Delivered != db.SendStateLater ||
		out.Undelivered == nil || out.Undelivered.ID != "keep-1" {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	kept := keeps()
	if len(kept) != 1 || kept[0].Params["text"] != "check the backup job" || kept[0].Params["client_msg_id"] != "keep-1" ||
		kept[0].Params["live_snapshot"] != nil || kept[0].MachineID != "box" || kept[0].SessionID != "s1" {
		t.Fatalf("kept %+v", kept)
	}
	if event := next(); event.State != proto.MessageSendProcessing {
		t.Fatalf("first state %+v", event)
	}
	if event := next(); event.State != proto.MessageSendKept {
		t.Fatalf("final state %+v", event)
	}
	if again := send(`{"text":"check the backup job","client_msg_id":"keep-1"}`); again.Code != http.StatusAccepted ||
		!strings.Contains(again.Body.String(), `"delivered":"later"`) {
		t.Fatalf("retry: %d %s", again.Code, again.Body)
	}
	restart() // Only the persistent receipt survives a restart.
	if again := send(`{"text":"check the backup job","client_msg_id":"keep-1"}`); again.Code != http.StatusAccepted {
		t.Fatalf("retry after a restart: %d %s", again.Code, again.Body)
	}
	if tries() != 1 || len(keeps()) != 1 {
		t.Fatalf("tries=%d keeps=%d, want one each", tries(), len(keeps()))
	}
}
