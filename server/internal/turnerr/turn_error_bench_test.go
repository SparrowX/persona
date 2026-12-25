package turnerr_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/turnerr"
)

// BenchmarkSessionWithoutTurnError: what a list round asks of one finished session with no turn error, nearly every
// session of every round: whether its turn failed in a way worth another try, and its latest error.
func BenchmarkSessionWithoutTurnError(b *testing.B) {
	c := proto.Session{SessionID: "s1", Status: proto.StatusDone, LastText: strings.Repeat("the last words of the turn ", 8)}
	b.ReportAllocs()
	for b.Loop() {
		if turnerr.TurnErrorTransient(c) {
			b.Fatal("a session without an error read as a transient failure")
		}
		if text, _ := turnerr.LatestTurnError(c); text != "" {
			b.Fatal("ordinary last words read as a turn error")
		}
	}
}
