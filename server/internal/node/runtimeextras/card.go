package runtimeextras

import "time"

// ReadCardWait is how long a card to read stays (proto.Interaction.TerminalOnly): nobody waits on it with a call, it
// says what another app asks until it was answered there.
const ReadCardWait = 24 * time.Hour

// CardWait is how long a runtime's card may wait for an answer: most (or ReadCardWait for a card to read,
// terminalOnly), or less when the runtime itself waits less (interaction.create's timeout_seconds).
func CardWait(seconds int, most time.Duration, terminalOnly bool) time.Duration {
	if terminalOnly {
		most = ReadCardWait
	}
	if asked := time.Duration(seconds) * time.Second; asked > 0 {
		return min(asked, most)
	}
	return most
}
