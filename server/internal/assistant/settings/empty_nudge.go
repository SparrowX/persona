package settings

import "errors"

// EmptyTurnNudgeMinAttempts / EmptyTurnNudgeMaxAttemptsCap bound the automatic empty-reply follow-up budget.
const (
	EmptyTurnNudgeMinAttempts    = 1
	EmptyTurnNudgeMaxAttemptsCap = 5
)

// ErrInvalidEmptyTurnNudgeMax marks an out-of-range profile budget write.
var ErrInvalidEmptyTurnNudgeMax = errors.New("empty_turn_nudge_max_attempts must be 1–5")

// ApplyEmptyTurnNudge validates and copies non-nil empty-turn nudge profile patches onto the saved pointers as fresh
// heap values; an out-of-range budget is rejected before any value is copied.
func ApplyEmptyTurnNudge(enabled **bool, max **int, inEnabled *bool, inMax *int) error {
	if inMax != nil && (*inMax < EmptyTurnNudgeMinAttempts || *inMax > EmptyTurnNudgeMaxAttemptsCap) {
		return ErrInvalidEmptyTurnNudgeMax
	}
	if inEnabled != nil {
		b := *inEnabled
		*enabled = &b
	}
	if inMax != nil {
		n := *inMax
		*max = &n
	}
	return nil
}
