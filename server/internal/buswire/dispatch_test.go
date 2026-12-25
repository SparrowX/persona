package buswire_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDispatchErrorRoundTrip(t *testing.T) {
	original := &rpc.Error{Code: "deadline", Message: "lane timeout", Data: json.RawMessage(`{"retryable":true,"reason":"busy"}`)}
	for _, tc := range []struct {
		name  string
		err   error
		coded error
		want  bool
	}{
		{"preflight", rpc.NotSent(context.DeadlineExceeded), original, true},
		{"no write", rpc.ErrNotWritten, original, true},
		{"uncoded", rpc.NotSent(context.Canceled), context.Canceled, true},
		{"after dispatch", context.DeadlineExceeded, original, false},
		{"link dropped", rpc.NotSent(rpc.ErrDropped), original, false},
		{"refused input", context.Canceled, &rpc.Error{Data: json.RawMessage(`{"delivered":"none"}`)}, false},
		{"uncertain", rpc.NotSent(context.Canceled), &rpc.Error{Data: json.RawMessage(`{"delivered":"unknown"}`)}, false},
		{"queued", rpc.NotSent(context.Canceled), &rpc.Error{Data: json.RawMessage(`{"delivered":"later"}`)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := json.Marshal(buswire.EncodeDispatchError(tc.err, tc.coded))
			if err != nil {
				t.Fatal(err)
			}
			var decoded rpc.Error
			if err := json.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			if buswire.NotDispatched(errors.Join(&decoded)) != tc.want {
				t.Fatalf("unexpected certainty: %s", wire)
			}
			if tc.coded == original {
				var data struct {
					Reason    string
					Retryable bool
				}
				if json.Unmarshal(decoded.Data, &data) != nil || data.Reason != "busy" || !data.Retryable || decoded.Code != original.Code || decoded.Message != original.Message || buswire.NotDispatched(original) {
					t.Fatalf("lost metadata or mutated source: %s, %s", wire, original.Data)
				}
			}
		})
	}
}
