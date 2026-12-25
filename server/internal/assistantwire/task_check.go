package assistantwire

import "time"

// TaskCheck is the latest automatic completion judgment of a task (Todo.Check). The verdict vocabulary is the
// manager's check verdicts: done, not_done, waiting, needs_user, undelivered, and unsure.
type TaskCheck struct {
	Verdict              string                `json:"verdict"`
	Reason               string                `json:"reason,omitempty"`
	At                   time.Time             `json:"at"`
	WorkSince            time.Time             `json:"work_since"`
	DeliveryVerification *DeliveryVerification `json:"delivery_verification,omitempty"`
}
