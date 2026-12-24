package assistantwire

import "time"

// PlanTurn1Failover records the single automatic Turn-1 zero-progress 503/529 failover
// performed for a planned task. Stored inside PlanTask JSONB (hub-owned, no DB migration).
type PlanTurn1Failover struct {
	FromMachine  string    `json:"from_machine,omitempty"`
	FromSession  string    `json:"from_session,omitempty"`
	FromLauncher string    `json:"from_launcher,omitempty"`
	FromModel    string    `json:"from_model,omitempty"`
	ToMachine    string    `json:"to_machine,omitempty"`
	ToSession    string    `json:"to_session,omitempty"`
	ToLauncher   string    `json:"to_launcher,omitempty"`
	ToModel      string    `json:"to_model,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	At           time.Time `json:"at,omitempty"`
}
