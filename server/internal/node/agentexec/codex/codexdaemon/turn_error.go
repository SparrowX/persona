package codexdaemon

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/transcript"
)

// ShouldCompleteTurn reports whether an app-server turn/completed event ends
// the thread's turn: either it matches the known active turn, or no turn was
// known yet (a turn that began before Persona joined) and it is not a repeat of
// the last ended turn.
func ShouldCompleteTurn(activeTurn, endedTurn, eventTurnID string) bool {
	return activeTurn == eventTurnID || (activeTurn == "" && eventTurnID != endedTurn)
}

// TurnCompletion is the failure/interruption verdict for a completed Codex
// app-server turn. Fields are unexported to keep app-exported-record at zero.
type TurnCompletion struct {
	failure     string
	failureKind string
	interrupted bool
}

// Failure returns the human-readable failure text, or "" when the turn did not fail.
func (c TurnCompletion) Failure() string { return c.failure }

// FailureKind returns the classified TurnErrorKind, or "" when none.
func (c TurnCompletion) FailureKind() string { return c.failureKind }

// Interrupted reports whether the turn ended due to user interruption (Esc).
func (c TurnCompletion) Interrupted() bool { return c.interrupted }

// ResolveTurnCompletion maps an app-server turn/completed status and raw error
// payload onto the thread's failure and interruption state.
func ResolveTurnCompletion(status string, rawErr json.RawMessage) TurnCompletion {
	c := TurnCompletion{interrupted: status == "interrupted"}
	if status == "failed" { // interrupted is the user's Esc, no failure
		if c.failure, c.failureKind = transcript.CodexTurnError(rawErr); c.failure == "" {
			c.failure = transcript.CodexTurnFailed // failed with no error to say why
		}
	}
	return c
}
