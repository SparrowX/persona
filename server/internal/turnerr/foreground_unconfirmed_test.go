package turnerr

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionTurnErrorCodeKeepsForegroundUnconfirmed(t *testing.T) {
	c := proto.Session{TurnError: "Result unconfirmed. Check the conversation before retrying.",
		TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorForegroundUnconfirmed}
	if got := SessionTurnErrorCode(c); got != proto.TurnErrorForegroundUnconfirmed {
		t.Fatalf("SessionTurnErrorCode = %q, want %q", got, proto.TurnErrorForegroundUnconfirmed)
	}
	if TurnErrorTransient(c) {
		t.Fatal("an unconfirmed foreground must not be automatically retried")
	}
}
