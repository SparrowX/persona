package codexdaemon

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveTurnCompletion(t *testing.T) {
	t.Run("transient http 503 failure", func(t *testing.T) {
		raw := json.RawMessage(`{"message":"unexpected status 503","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}}}`)
		got := ResolveTurnCompletion("failed", raw)
		if got.Failure() != "unexpected status 503" || got.FailureKind() != proto.TurnErrorTransient || got.Interrupted() {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("usage limit failure", func(t *testing.T) {
		raw := json.RawMessage(`{"message":"You've hit your usage limit.","codexErrorInfo":"usageLimitExceeded"}`)
		got := ResolveTurnCompletion("failed", raw)
		if got.FailureKind() != proto.TurnErrorUsageLimit || got.Interrupted() {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("failed with nil error falls back to generic failure", func(t *testing.T) {
		got := ResolveTurnCompletion("failed", nil)
		if got.Failure() == "" || got.Interrupted() {
			t.Fatalf("failed with no error said nothing: %+v", got)
		}
	})

	t.Run("interrupted is not a failure", func(t *testing.T) {
		raw := json.RawMessage(`{"message":"interrupted"}`)
		got := ResolveTurnCompletion("interrupted", raw)
		if got.Failure() != "" || got.FailureKind() != "" || !got.Interrupted() {
			t.Fatalf("user Esc became a failure: %+v", got)
		}
	})

	t.Run("completed clears failure and interruption", func(t *testing.T) {
		got := ResolveTurnCompletion("completed", nil)
		if got.Failure() != "" || got.FailureKind() != "" || got.Interrupted() {
			t.Fatalf("completed = %+v", got)
		}
	})
}

func TestShouldCompleteTurn(t *testing.T) {
	if !ShouldCompleteTurn("t1", "", "t1") {
		t.Fatal("active turn did not match its own completion")
	}
	if ShouldCompleteTurn("t1", "", "t0") {
		t.Fatal("another turn's end ended active turn t1")
	}
	if !ShouldCompleteTurn("", "", "t-before") {
		t.Fatal("turn begun before joining did not complete")
	}
	if ShouldCompleteTurn("", "t-fail", "t-fail") {
		t.Fatal("repeated turn/completed for already-ended turn was accepted again")
	}
}
