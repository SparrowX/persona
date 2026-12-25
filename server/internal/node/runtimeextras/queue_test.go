package runtimeextras

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// What waits in the runtime is what a session lists, with the actions the runtime has for it; the transcript's queue, too
// late for those, shows when nothing does, and only while the session works.
func TestTranscriptQueue(t *testing.T) {
	inRuntime, inClaude := []string{"waits in the runtime"}, []string{"typed into Claude Code"}
	for _, tc := range []struct {
		status        string
		queued, queue []string
		want          []string
		offers        bool
	}{
		{proto.StatusWorking, inRuntime, inClaude, inRuntime, true},
		{proto.StatusWorking, inRuntime, nil, inRuntime, true},
		{proto.StatusWorking, nil, inClaude, inClaude, false},
		{proto.StatusBlocked, nil, inClaude, inClaude, false},
		{proto.StatusWorking, nil, nil, nil, true},
		{proto.StatusDone, inRuntime, inClaude, inRuntime, true}, // the runtime holds it after a stop
		{proto.StatusDone, nil, inClaude, nil, true},             // left over in the transcript
	} {
		shared := &proto.SessionCapabilities{QueueEdit: proto.Bool(true), QueueSendNow: proto.Bool(true)}
		s := &proto.Session{Status: tc.status, Queued: tc.queued, Capabilities: shared}
		TranscriptQueue(s, tc.queue)
		if c := s.Capabilities; !slices.Equal(s.Queued, tc.want) || *c.QueueEdit != tc.offers || *c.QueueSendNow != tc.offers {
			t.Errorf("%+v: lists %q, edit %v, send now %v", tc, s.Queued, *c.QueueEdit, *c.QueueSendNow)
		}
		if !*shared.QueueEdit || !*shared.QueueSendNow {
			t.Fatalf("%+v changed what other rows share", tc)
		}
	}
	bare := &proto.Session{Status: proto.StatusWorking}
	if TranscriptQueue(bare, inClaude); !slices.Equal(bare.Queued, inClaude) || bare.Capabilities != nil {
		t.Errorf("a row without capabilities: %+v", bare)
	}
}

// An edit passes on the queue the app shows whenever the app names it, so the runtime can tell that it changed.
func TestSessionQueueEditParams(t *testing.T) {
	for _, tc := range []struct {
		params string
		keep   string
		want   map[string]any
	}{
		{`{"keep":[1,0]}`, `[1,0]`, map[string]any{"session_id": "s"}},
		{`{"keep":[],"expected_queue":["a"]}`, `[]`, map[string]any{"session_id": "s", "expected_queue": []string{"a"}}},
		{`{"keep":null,"expected_queue":[]}`, "", map[string]any{"session_id": "s", "expected_queue": []string{}}},
		{`{"keep":[0],"expected_unconfirmed":[0]}`, `[0]`, map[string]any{"session_id": "s", "expected_queue": []string(nil), "expected_unconfirmed": []int{0}}},
	} {
		got, err := SessionQueueEditParams("s", []byte(tc.params))
		if err != nil {
			t.Fatal(err)
		}
		if tc.keep != "" {
			tc.want["keep"] = json.RawMessage(tc.keep)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s gives %v, want %v", tc.params, got, tc.want)
		}
	}
}
